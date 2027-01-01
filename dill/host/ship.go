package host

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// What shipping bound files into BindRoot does, see [Recipe.ShipBinds]. All of
// it works on paths relative to BindRoot, through [os.Root], so that no link in
// either tree can lead it elsewhere. Names in text are relative to BindRoot, and
// content is never in text.

const (
	// shipMaxFiles and shipMaxBytes bound what one request ships.
	shipMaxFiles = 4096
	shipMaxBytes = 256 << 20
	// shipConflictsListed is how many conflicting paths a refusal names.
	shipConflictsListed = 20

	restartReason = "bound file changed"
)

// shipFile is one file of the project that a service binds.
type shipFile struct {
	rel      string
	stack    string
	size     int64
	mode     fs.FileMode
	sum      string // keyed digest of the project's content
	verb     Verb   // create, update or none
	host     string // keyed digest of the file on the host when planned; empty if there was none
	hostSize int64  // and its size, for one that is replaced or removed
	record   bool   // none, but the ledger does not have it yet
	services []string
	note     string // why one that is gone from the project stays
}

// shipFolder is a bind source that holds data: made if it is missing, and then
// given to owner when the recipe names one.
type shipFolder struct {
	rel      string
	services []string
	owner    *config.FolderOwner
}

// shipPlan is what [Recipe.ShipBinds] would do now.
type shipPlan struct {
	stack, root, bindRoot string
	// keyed is the keyed digest the ledger holds, to compare a file on the host
	// with a shipped one.
	keyed func(stack, rel, plain string) string
	files []shipFile
	// gone are delivered files that are no longer in the project, each to be
	// removed or only named.
	gone    []shipFile
	folders []shipFolder
	// holds is the absolute bind sources that hold files once these are shipped.
	holds map[string]bool
	// restart is the services whose bound files are replaced, and why, and
	// those an earlier run still owes it, see [shipPlan.settleRestarts].
	restart map[string]string
	// replaced names, for each of those services, the files that are the reason.
	replaced map[string][]string
	ledger   bindLedger
	// keepFor is the request that keeps what it replaces, see [Host.keepFiles],
	// and containers what each service that binds such a file runs in.
	keepFor    string
	containers map[string]string
}

// bindEntry is what Dill knows of one file it shipped. Pending is the digest it
// was about to write, kept so that a crash between the write and the record
// does not make Dill's own file look foreign.
type bindEntry struct {
	Sum     string `json:"sum"`
	Pending string `json:"pending,omitempty"`
}

// bindLedger is the files Dill shipped for one stack, with keyed digests: a
// config that holds a secret cannot be guessed from it.
type bindLedger struct {
	Version int                  `json:"version"`
	Stack   string               `json:"stack"`
	Files   map[string]bindEntry `json:"files"`
	// Owed is the services that have to restart for a file that was delivered,
	// each with the container, and the start of it, that has not read it. It is
	// written before the file is replaced and never cleared by a restart: a
	// container that has started since no longer matches.
	Owed map[string]string `json:"owed,omitempty"`
}

func (h *Host) ledgerPath(stack string) string {
	sum := sha256.Sum256([]byte(stack))
	return filepath.Join(h.stateDir, "bindfiles", hex.EncodeToString(sum[:16])+".json")
}

func (h *Host) readLedger(stack string) (bindLedger, error) {
	empty := bindLedger{Version: 1, Stack: stack, Files: map[string]bindEntry{}}
	data, err := os.ReadFile(h.ledgerPath(stack))
	if errors.Is(err, fs.ErrNotExist) {
		return empty, nil
	}
	var l bindLedger
	if err != nil || json.Unmarshal(data, &l) != nil || l.Version != 1 || l.Stack != stack {
		return empty, &Error{Reason: ReasonStateUnavailable, Detail: "the record of shipped files cannot be read"}
	}
	if l.Files == nil {
		l.Files = map[string]bindEntry{}
	}
	return l, nil
}

// writeLedger replaces the record atomically.
func (h *Host) writeLedger(l bindLedger) error {
	unavailable := func() error {
		return &Error{Reason: ReasonStateUnavailable, Detail: "the record of shipped files cannot be written"}
	}
	dir := filepath.Dir(h.ledgerPath(l.Stack))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return unavailable()
	}
	data, err := json.Marshal(l)
	if err != nil {
		return unavailable()
	}
	tmp, err := os.CreateTemp(dir, ".ledger-*")
	if err != nil {
		return unavailable()
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = coordination.Sync(tmp)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil || os.Rename(tmp.Name(), h.ledgerPath(l.Stack)) != nil {
		return unavailable()
	}
	return syncDirectory(dir)
}

func syncDirectory(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return coordination.Sync(d)
}

// keyed is the digest that goes in the record.
func (h *Host) keyed(stack, rel, plain string) string {
	return h.state.Sign([]byte("bindfile\x00" + stack + "\x00" + rel + "\x00" + plain))
}

// hashFile reads a file once and returns its plain and keyed digests.
func (h *Host) hashFile(root *os.Root, stack, rel string) (string, error) {
	f, err := root.Open(rel)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return "", err
	}
	return h.keyed(stack, rel, hex.EncodeToString(sum.Sum(nil))), nil
}

// errLinked and errWrongKind say what a path was.
var (
	errLinked    = errors.New("a link")
	errWrongKind = errors.New("a folder where a file is needed, or a file where a folder is")
)

// plain is Lstat of rel, refusing a link anywhere along it and a file where a
// folder is needed. A missing path is [fs.ErrNotExist].
func plain(root *os.Root, rel string) (fs.FileInfo, error) {
	var info fs.FileInfo
	parts := strings.Split(rel, "/")
	for i := range parts {
		prefix := path.Join(parts[:i+1]...)
		var err error
		info, err = root.Lstat(prefix)
		if err != nil {
			return nil, err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: %s", errLinked, prefix)
		}
		if i < len(parts)-1 && !info.IsDir() {
			return nil, fmt.Errorf("%w: %s", errWrongKind, prefix)
		}
	}
	return info, nil
}

// deployedServices are the services an Up with these fields deploys.
func deployedServices(cfg *config.DillConfig, r Request) map[string]bool {
	chosen := map[string]bool{}
	var choose func(string)
	choose = func(name string) {
		if chosen[name] || cfg.Services[name] == nil {
			return
		}
		chosen[name] = true
		// A save is of the services it names and of no other.
		if !r.NoDeps && r.Action != Save {
			for _, dependency := range cfg.Services[name].DependsOn {
				choose(dependency)
			}
		}
	}
	if len(r.Services) == 0 {
		for name := range cfg.Services {
			choose(name)
		}
		return chosen
	}
	for _, name := range r.Services {
		choose(name)
	}
	return chosen
}

// bindSource is one relative bind of a service or job, as a path inside
// BindRoot. service is empty for a job's.
type bindSource struct {
	service, rel, abs string
	owner             *config.FolderOwner
}

// shippedWorkloads are the services that are deployed and the jobs whose binds
// go with them. A whole-stack Up takes every job, since a manual one runs later
// through the Job action, which ships nothing; one with Services takes the jobs
// their hooks reach.
func shippedWorkloads(cfg *config.DillConfig, r Request) []config.StorageWorkload {
	chosen := deployedServices(cfg, r)
	jobs := map[string]bool{}
	var reach func(string)
	reach = func(name string) {
		job := cfg.Jobs[name]
		if jobs[name] || job == nil {
			return
		}
		jobs[name] = true
		for _, dep := range job.AfterJobs {
			reach(dep)
		}
	}
	for name := range chosen {
		jobs[config.SnapshotWorkload(name)] = true
		if h := cfg.Services[name].Hooks; h != nil {
			for _, hook := range slices.Concat(h.BeforeUp, h.AfterUp, h.BeforeDown, h.AfterDown) {
				reach(hook.Job)
			}
			for _, job := range slices.Concat(h.Check, h.CanStop, h.BeforeStop, h.AfterStart) {
				reach(job)
			}
		}
	}
	return slices.DeleteFunc(cfg.StorageWorkloads(), func(w config.StorageWorkload) bool {
		if w.Job {
			return len(r.Services) > 0 && !jobs[w.Name]
		}
		return !chosen[w.Name]
	})
}

// bindSources lists the relative binds of what is shipped.
func bindSources(ev *evaluated) ([]bindSource, error) {
	var out []bindSource
	for _, w := range shippedWorkloads(ev.cfg, ev.request) {
		volumes, err := w.Workload.NormalizedVolumes()
		if err != nil {
			return nil, &Error{Reason: ReasonInvalidConfig, Detail: detail(err.Error(), ev.values)}
		}
		name := w.Name
		if w.Job {
			name = ""
		}
		for _, v := range volumes {
			rel, ok := insideOf(ev.bindRoot, v.Source)
			if v.Type != "bind" || !ok {
				continue
			}
			out = append(out, bindSource{service: name, rel: rel, abs: filepath.Clean(v.Source), owner: v.Owner})
		}
	}
	return out, nil
}

func covers(source, file string) bool {
	return source == "." || file == source || strings.HasPrefix(file, source+"/")
}

// shipping computes what Up would ship, and refuses what it must not touch. It
// reads the project and BindRoot only. It is nil when the recipe does not ship.
func (h *Host) shipping(ev *evaluated) (*shipPlan, error) {
	if ev.request.Recipe == nil || !ev.request.Recipe.ShipBinds {
		return nil, nil
	}
	ledger, err := h.readLedger(ev.stack)
	if err != nil {
		return nil, err
	}
	plan := &shipPlan{keyed: h.keyed, stack: ev.stack, root: ev.root, bindRoot: ev.bindRoot, holds: map[string]bool{}, restart: map[string]string{}, replaced: map[string][]string{}, ledger: ledger}
	upload, err := os.OpenRoot(ev.root)
	if err != nil {
		return nil, &Error{Reason: ReasonInvalidRequest, Detail: "Root cannot be read"}
	}
	defer upload.Close()
	target, err := os.OpenRoot(ev.bindRoot)
	if err != nil {
		return nil, &Error{Reason: ReasonInvalidRequest, Detail: "BindRoot cannot be read"}
	}
	defer target.Close()
	sources, err := bindSources(ev)
	if err != nil {
		return nil, err
	}
	invalid := func(format string, args ...any) error {
		return &Error{Reason: ReasonInvalidConfig, Detail: fmt.Sprintf(format, args...)}
	}
	files := map[string]*shipFile{}
	folders := map[string]*shipFolder{}
	var total int64
	for _, source := range sources {
		info, err := plain(upload, source.rel)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// Not in the project: a folder for data.
			if folders[source.rel], err = addFolder(folders[source.rel], source); err != nil {
				return nil, invalid("%v", err)
			}
			continue
		case errors.Is(err, errLinked), errors.Is(err, errWrongKind):
			return nil, invalid("the project binds %s, which is not a plain file or folder: %v", source.rel, err)
		case err != nil:
			return nil, &Error{Reason: ReasonInvalidRequest, Detail: "the project cannot be read"}
		}
		var found []string
		switch {
		case info.Mode().IsRegular():
			found = []string{source.rel}
		case info.IsDir():
			err := fs.WalkDir(upload.FS(), source.rel, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				switch {
				case d.IsDir():
					return nil
				case d.Type().IsRegular():
					found = append(found, p)
					return nil
				}
				return invalid("the project has %s, which is not a plain file or folder", p)
			})
			if err != nil {
				if failure, ok := errors.AsType[*Error](err); ok {
					return nil, failure
				}
				return nil, &Error{Reason: ReasonInvalidRequest, Detail: "the project cannot be read"}
			}
		default:
			return nil, invalid("the project binds %s, which is not a plain file or folder", source.rel)
		}
		if len(found) == 0 {
			// An empty folder is a folder for data too.
			if folders[source.rel], err = addFolder(folders[source.rel], source); err != nil {
				return nil, invalid("%v", err)
			}
			continue
		}
		plan.holds[source.abs] = true
		for _, rel := range found {
			f := files[rel]
			if f == nil {
				fi, err := upload.Lstat(rel)
				if err != nil {
					return nil, &Error{Reason: ReasonInvalidRequest, Detail: "the project cannot be read"}
				}
				total += fi.Size()
				if len(files) >= shipMaxFiles || total > shipMaxBytes {
					return nil, invalid("the project binds more than %d files or %d MiB, which is more than one request ships", shipMaxFiles, shipMaxBytes>>20)
				}
				f = &shipFile{rel: rel, stack: ev.stack, size: fi.Size(), mode: fi.Mode().Perm()}
				files[rel] = f
			}
			if source.service != "" && !slices.Contains(f.services, source.service) {
				f.services = append(f.services, source.service)
			}
		}
	}
	var conflicts []string
	for _, rel := range slices.Sorted(maps.Keys(files)) {
		f := files[rel]
		slices.Sort(f.services)
		if f.sum, err = h.hashFile(upload, ev.stack, rel); err != nil {
			return nil, &Error{Reason: ReasonInvalidRequest, Detail: "the project cannot be read"}
		}
		bad, err := h.classify(target, ledger, f)
		if err != nil {
			return nil, err
		}
		if bad != "" {
			conflicts = append(conflicts, bad)
		}
		plan.files = append(plan.files, *f)
	}
	if len(conflicts) > 0 {
		return nil, conflict(conflicts)
	}
	// What the whole recipe binds, chosen or not.
	whole := *ev
	whole.request.Services = nil
	bound, err := bindSources(&whole)
	if err != nil {
		return nil, err
	}
	for _, rel := range slices.Sorted(maps.Keys(ledger.Files)) {
		if files[rel] != nil || !filepath.IsLocal(rel) {
			continue
		}
		if _, err := plain(upload, rel); !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, errWrongKind) {
			continue
		}
		// An Up of only some services speaks of their folders alone.
		if len(ev.request.Services) > 0 && !slices.ContainsFunc(sources, func(s bindSource) bool { return covers(s.rel, rel) }) {
			continue
		}
		if f, ok := h.gone(target, ledger, sources, bound, rel); ok {
			plan.gone = append(plan.gone, f)
		}
	}
	for _, rel := range slices.Sorted(maps.Keys(folders)) {
		if _, err := plain(target, rel); errors.Is(err, fs.ErrNotExist) {
			slices.Sort(folders[rel].services)
			plan.folders = append(plan.folders, *folders[rel])
		}
		// Anything else already there is the host's own.
	}
	// A service restarts when a file it binds is replaced.
	for _, f := range plan.all() {
		if f.verb != VerbUpdate && f.verb != VerbRemove {
			continue
		}
		for _, source := range sources {
			// A job is not restarted: its next run reads the new file.
			if source.service != "" && covers(source.rel, f.rel) {
				plan.restart[source.service] = restartReason
				// Two binds of a service may cover one file.
				if names := plan.replaced[source.service]; len(names) == 0 || names[len(names)-1] != f.rel {
					plan.replaced[source.service] = append(names, f.rel)
				}
			}
		}
	}
	return plan, nil
}

// addFolder adds source to the folder it binds. Two binds of one folder that
// name different owners cannot both be done.
func addFolder(f *shipFolder, source bindSource) (*shipFolder, error) {
	if f == nil {
		f = &shipFolder{rel: source.rel}
	}
	if source.service != "" && !slices.Contains(f.services, source.service) {
		f.services = append(f.services, source.service)
	}
	if source.owner != nil {
		if f.owner != nil && *f.owner != *source.owner {
			return f, fmt.Errorf("the mounts of %s name different owners", f.rel)
		}
		f.owner = source.owner
	}
	return f, nil
}

// makeFolder makes a data folder. An owner is set only on the folder this call
// creates, never on one that is there.
func makeFolder(target *os.Root, f shipFolder) error {
	if f.owner == nil {
		return target.MkdirAll(f.rel, 0o755)
	}
	if err := target.MkdirAll(path.Dir(f.rel), 0o755); err != nil {
		return err
	}
	switch err := target.Mkdir(f.rel, 0o755); {
	case errors.Is(err, fs.ErrExist):
		return nil
	case err != nil:
		return err
	}
	if err := target.Lchown(f.rel, f.owner.UID, f.owner.GID); err != nil {
		// Left behind it would be root's, and never changed again.
		return errors.Join(err, target.Remove(f.rel))
	}
	return nil
}

// gone is what Up does about a file that was delivered and is no longer in the
// project. It is removed only where nothing can be lost or broken by it: still
// as Dill wrote it, and inside a folder the recipe binds. Anything else is only
// named. ok is false for a file that is not there any more, which needs no
// word.
func (h *Host) gone(target *os.Root, ledger bindLedger, sources, bound []bindSource, rel string) (f shipFile, ok bool) {
	f = shipFile{rel: rel, stack: ledger.Stack, verb: VerbKeep}
	if _, err := plain(target, rel); errors.Is(err, fs.ErrNotExist) || errors.Is(err, errWrongKind) {
		return f, false
	}
	// Bound by name, by any workload: it cannot do without the file.
	if slices.ContainsFunc(bound, func(s bindSource) bool { return s.rel == rel }) {
		f.note = "gone from the project, but the recipe still binds it, so it stays on the host"
		return f, true
	}
	inside := false
	for _, source := range sources {
		if !covers(source.rel, rel) {
			continue
		}
		inside = true
		if source.service != "" && !slices.Contains(f.services, source.service) {
			f.services = append(f.services, source.service)
		}
	}
	slices.Sort(f.services)
	if !inside {
		f.note = "gone from the project; no bound folder holds it, so it stays on the host"
		return f, true
	}
	entry := ledger.Files[rel]
	have, err := h.hashFile(target, ledger.Stack, rel)
	if err != nil || have != entry.Sum && have != entry.Pending {
		f.note = "gone from the project; it was changed since Dill delivered it, so it stays on the host"
		return f, true
	}
	if info, err := target.Lstat(rel); err == nil {
		f.hostSize = info.Size()
	}
	f.verb, f.host = VerbRemove, have
	return f, true
}

// classify says what shipping f does on the host, and returns the path as a
// conflict when it must not. Names are relative to BindRoot.
func (h *Host) classify(target *os.Root, ledger bindLedger, f *shipFile) (string, error) {
	info, err := plain(target, f.rel)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		f.verb = VerbCreate
		return "", nil
	case errors.Is(err, errLinked):
		return f.rel + " (a link)", nil
	case errors.Is(err, errWrongKind):
		return f.rel + " (a path along it is a file)", nil
	case err != nil:
		return "", &Error{Reason: ReasonInternal, Detail: "BindRoot cannot be read"}
	case info.IsDir():
		return f.rel + " (a folder)", nil
	case !info.Mode().IsRegular():
		return f.rel + " (not a file)", nil
	}
	have, err := h.hashFile(target, h.stackOf(ledger), f.rel)
	if err != nil {
		return f.rel + " (cannot be read)", nil
	}
	entry, known := ledger.Files[f.rel]
	switch {
	case have == f.sum:
		f.host = have
		f.verb = VerbNone
		f.record = !known || (entry.Sum != have && entry.Pending != have)
	case known && (have == entry.Sum || have == entry.Pending):
		f.host, f.hostSize = have, info.Size()
		f.verb = VerbUpdate
	default:
		return f.rel + " (differs, and Dill did not write it or it was changed since)", nil
	}
	return "", nil
}

func (h *Host) stackOf(l bindLedger) string { return l.Stack }

// conflict is the refusal that names what differs.
func conflict(paths []string) error {
	listed := paths
	more := ""
	if len(listed) > shipConflictsListed {
		listed, more = listed[:shipConflictsListed], fmt.Sprintf(" and %d more", len(paths)-shipConflictsListed)
	}
	return &Error{Reason: ReasonBindConflict, Detail: "these paths in the stack's folder block the deploy, and nothing was changed: " +
		strings.Join(listed, ", ") + more + ". Move or delete them to let the deploy put its files there"}
}

// all are the project's files and the delivered ones it no longer has.
func (p *shipPlan) all() []shipFile { return slices.Concat(p.files, p.gone) }

// changes is what the plan shows: each file and each folder, and nothing else.
func (p *shipPlan) changes() []Change {
	if p == nil {
		return nil
	}
	var out []Change
	for _, f := range p.folders {
		out = append(out, Change{Resource: Resource{Kind: Folder, Name: f.rel, Service: single(f.services)}, Verb: VerbCreate})
	}
	for _, f := range p.all() {
		out = append(out, Change{Resource: Resource{Kind: File, Name: f.rel, Service: single(f.services)}, Verb: f.verb, Detail: f.note})
	}
	return out
}

func single(services []string) string {
	if len(services) == 1 {
		return services[0]
	}
	return ""
}

// restarted is the files each service is restarted for. A restart that an
// earlier run still owes names none.
func (p *shipPlan) restarted() map[string][]string {
	if p == nil {
		return nil
	}
	return p.replaced
}

// restarts is the services to restart, for Deploy. It is the plan's own map,
// which [shipPlan.settleRestarts] still changes once the engine is open.
func (p *shipPlan) restarts() map[string]string {
	if p == nil {
		return nil
	}
	return p.restart
}

// settleRestarts looks at the containers of the services that are deployed: an
// earlier run may have delivered a file and ended before the restart, which is
// then still to be done. Each restart is noted against the container as it is
// now, for [Host.shipOut] to record before it replaces anything.
func (p *shipPlan) settleRestarts(ctx context.Context, engine orchestrator.Engine, ev *evaluated) error {
	if p == nil {
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(deployedServices(ev.cfg, ev.request))) {
		replaced, owed := p.restart[name] != "", p.ledger.Owed[name]
		if !replaced && owed == "" {
			continue
		}
		status, err := engine.ServiceStatus(ctx, ev.cfg.Services[name].EffectiveContainerName(p.stack, name))
		switch {
		case errors.Is(err, orchestrator.ErrNotFound):
			// What is created reads the files as they are.
			delete(p.restart, name)
			delete(p.ledger.Owed, name)
			continue
		case err != nil:
			return err
		case status == nil:
			return &Error{Reason: ReasonEngineError, Detail: "the engine gave no state of service " + name}
		}
		mark := status.ID + "@" + status.StartedAt
		if !replaced && owed != mark {
			delete(p.ledger.Owed, name)
			continue
		}
		p.restart[name] = restartReason
		if p.ledger.Owed == nil {
			p.ledger.Owed = map[string]string{}
		}
		p.ledger.Owed[name] = mark
	}
	return nil
}

// holdsData says whether a bind source holds files once the plan has run.
func (p *shipPlan) holdsData(source string) bool { return p != nil && p.holds[source] }

// reproduces is what strandedBinds asks of a move to the source want. Inside
// BindRoot, or where ShipBinds puts files, the move is Dill's own, and the old
// path must be kept entirely. Anywhere else the operator pointed the bind there:
// it only must not be missing or empty.
func (ev *evaluated) reproduces(want, had string) (bool, string) {
	inside := ev.ship.holdsData(want)
	if rel, err := filepath.Rel(ev.bindRoot, want); ev.bindRoot != "" && err == nil && filepath.IsLocal(rel) {
		inside = true
	}
	if !inside {
		return holdsData(want), ""
	}
	return ev.ship.reproduces(want, had)
}

// maxReproduceEntries bounds how many entries of an old bind source, folders
// included, are compared.
const maxReproduceEntries = 10000

// holdsSame says whether the entry of the new source with this name is a regular
// file with exactly the content of f, which is size bytes long.
type holdsSame func(name string, f *os.File, size int64) bool

// openPlain opens a regular file without following a link or waiting on a
// device or pipe, which the owner of an old bind source can swap in for it.
func openPlain(root *os.Root, name string) (*os.File, int64, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	return checkedPlain(f, nil)
}

func checkedPlain(f *os.File, err error) (*os.File, int64, error) {
	if err != nil {
		return nil, 0, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, 0, errors.New("not a regular file")
	}
	return f, info.Size(), nil
}

// sameBytes compares two files of the same size, reading no more than that.
func sameBytes(a, b *os.File, size int64) bool {
	x, y := make([]byte, 32<<10), make([]byte, 32<<10)
	ra, rb := io.LimitReader(a, size+1), io.LimitReader(b, size+1)
	for {
		n, err := io.ReadFull(ra, x)
		m, err2 := io.ReadFull(rb, y)
		if n != m || !bytes.Equal(x[:n], y[:m]) {
			return false
		}
		if err != nil || err2 != nil {
			return (err == io.EOF || err == io.ErrUnexpectedEOF) && (err2 == io.EOF || err2 == io.ErrUnexpectedEOF)
		}
	}
}

// reproduces is for a bind that moves from the path had to the source want. It
// says whether the move keeps what had holds, and if not, the first thing in had
// that it would not: an entry that is not a regular file, a file that is missing
// from the new source, or one whose content differs. The new source is what it
// holds now when that is data, which an earlier Apply that failed can have left
// there, and otherwise what ShipBinds would put in it. shipped is false when
// neither holds anything. It returns a path inside had and never content, links
// are not followed, and what cannot be read or is past the bound is not kept.
func (p *shipPlan) reproduces(want, had string) (shipped bool, left string) {
	var same holdsSame
	switch {
	case holdsData(want):
		var closeWant func()
		same, closeWant = diskSame(want)
		defer closeWant()
	case p.holdsData(want):
		same = p.shippedSame(want)
	default:
		return false, ""
	}
	f, size, err := checkedPlain(os.OpenFile(had, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0))
	if err == nil {
		defer f.Close()
		if !same("", f, size) {
			return true, filepath.Base(had)
		}
		return true, ""
	}
	if info, lerr := os.Lstat(had); lerr != nil || !info.IsDir() {
		return true, filepath.Base(had)
	}
	root, err := os.OpenRoot(had)
	if err != nil {
		return true, filepath.Base(had)
	}
	defer root.Close()
	entries := 0
	failed := fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return errors.New(name)
		}
		if entries++; entries > maxReproduceEntries {
			return errors.New(name)
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return errors.New(name)
		}
		in, size, err := openPlain(root, name)
		if err != nil {
			return errors.New(name)
		}
		defer in.Close()
		if !same(name, in, size) {
			return errors.New(name)
		}
		return nil
	})
	if failed != nil {
		return true, failed.Error()
	}
	return true, ""
}

// diskSame compares with what the new source holds now. A new source that is a
// file holds only itself, as the old path if that is a file too.
func diskSame(want string) (holdsSame, func()) {
	none := func(string, *os.File, int64) bool { return false }
	info, err := os.Lstat(want)
	if err != nil {
		return none, func() {}
	}
	if !info.IsDir() {
		return func(name string, a *os.File, size int64) bool {
			if name != "" {
				return false
			}
			b, bsize, err := checkedPlain(os.OpenFile(want, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0))
			if err != nil {
				return false
			}
			defer b.Close()
			return bsize == size && sameBytes(a, b, size)
		}, func() {}
	}
	root, err := os.OpenRoot(want)
	if err != nil {
		return none, func() {}
	}
	return func(name string, a *os.File, size int64) bool {
		if name == "" {
			return false
		}
		b, bsize, err := openPlain(root, name)
		if err != nil {
			return false
		}
		defer b.Close()
		return bsize == size && sameBytes(a, b, size)
	}, func() { root.Close() }
}

// shippedSame compares with what ShipBinds would put in the new source.
func (p *shipPlan) shippedSame(want string) holdsSame {
	rel, err := filepath.Rel(p.bindRoot, want)
	if err != nil || !filepath.IsLocal(rel) && rel != "." {
		return func(string, *os.File, int64) bool { return false }
	}
	rel = filepath.ToSlash(rel)
	files := map[string]shipFile{}
	for _, f := range p.files {
		switch {
		case rel == ".":
			files[f.rel] = f
		case f.rel == rel:
			files[""] = f
		case strings.HasPrefix(f.rel, rel+"/"):
			files[strings.TrimPrefix(f.rel, rel+"/")] = f
		}
	}
	return func(name string, in *os.File, size int64) bool {
		f, ok := files[name]
		if !ok || f.size != size {
			return false
		}
		sum := sha256.New()
		if _, err := io.Copy(sum, io.LimitReader(in, size+1)); err != nil {
			return false
		}
		return p.keyed(p.stack, f.rel, hex.EncodeToString(sum.Sum(nil))) == f.sum
	}
}

// writes counts the steps that change the host.
func (p *shipPlan) writes() bool {
	if p == nil {
		return false
	}
	if len(p.folders) > 0 {
		return true
	}
	for _, f := range p.all() {
		if f.verb != VerbNone && f.verb != VerbKeep || f.record {
			return true
		}
	}
	return false
}

// shipStep is how a caller follows the steps of [Host.shipOut].
type shipStep struct {
	start func(Resource) error
	done  func(Resource)
	fail  func(Resource, Reason, error)
}

func (s shipStep) begin(r Resource) error {
	if s.start == nil {
		return nil
	}
	return s.start(r)
}

func (s shipStep) finish(r Resource) {
	if s.done != nil {
		s.done(r)
	}
}

func (s shipStep) abort(r Resource, reason Reason, err error) error {
	if s.fail != nil {
		s.fail(r, reason, err)
	}
	return &Error{Reason: reason, Detail: err.Error()}
}

// shipOut does what the plan said. Before any file is replaced the digests about
// to be written go into the record, so that a crash leaves nothing that looks
// foreign. A file that is no longer as planned is not touched. An error is an
// [*Error], and the request that gets it has begun to change the host.
func (h *Host) shipOut(ctx context.Context, p *shipPlan, step shipStep) error {
	if !p.writes() {
		return nil
	}
	upload, err := os.OpenRoot(p.root)
	if err != nil {
		return step.abort(Resource{}, ReasonInternal, errors.New("the project cannot be read"))
	}
	defer upload.Close()
	target, err := os.OpenRoot(p.bindRoot)
	if err != nil {
		return step.abort(Resource{}, ReasonInternal, errors.New("BindRoot cannot be read"))
	}
	defer target.Close()
	if p.keepFor != "" {
		// Before the first write, and before the record says one is pending.
		if err := h.keepFiles(p); err != nil {
			return step.abort(Resource{}, ReasonBindConflict, err)
		}
		if applyHook != nil {
			applyHook("kept")
		}
	}
	ledger := p.ledger
	for _, f := range p.files {
		if f.verb == VerbCreate || f.verb == VerbUpdate {
			// What is on the host now is Dill's, so it is the digest to fall back
			// to; the content about to be written is pending until it is renamed.
			entry := ledger.Files[f.rel]
			if f.host != "" {
				entry.Sum = f.host
			}
			entry.Pending = f.sum
			ledger.Files[f.rel] = entry
		}
	}
	if err := h.writeLedger(ledger); err != nil {
		return step.abort(Resource{}, ReasonStateUnavailable, err)
	}
	for _, f := range p.folders {
		res := Resource{Kind: Folder, Name: f.rel, Service: single(f.services)}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := step.begin(res); err != nil {
			return step.abort(res, ReasonStateUnavailable, err)
		}
		if err := makeFolder(target, f); err != nil {
			return step.abort(res, ReasonInternal, fmt.Errorf("the folder %s could not be made", f.rel))
		}
		step.finish(res)
	}
	for _, f := range p.all() {
		if f.verb == VerbKeep || f.verb == VerbNone && !f.record {
			continue
		}
		res := Resource{Kind: File, Name: f.rel, Service: single(f.services)}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := step.begin(res); err != nil {
			return step.abort(res, ReasonStateUnavailable, err)
		}
		if f.verb == VerbRemove {
			if err := h.removeFile(target, f); err != nil {
				return step.abort(res, ReasonInternal, err)
			}
			delete(ledger.Files, f.rel)
			step.finish(res)
			continue
		}
		if f.verb != VerbNone {
			if err := h.replaceFile(upload, target, f); err != nil {
				if failure, ok := errors.AsType[*Error](err); ok {
					return step.abort(res, failure.Reason, errors.New(failure.Detail))
				}
				return step.abort(res, ReasonInternal, err)
			}
		}
		ledger.Files[f.rel] = bindEntry{Sum: f.sum}
		step.finish(res)
	}
	if err := h.writeLedger(ledger); err != nil {
		return step.abort(Resource{}, ReasonStateUnavailable, err)
	}
	return nil
}

// shipBinds is the first change of an Apply that ships.
func (a *applyRun) shipBinds(ctx context.Context) error {
	item := func(r Resource) *item { return a.byKey[key(r.Kind, r.Name)] }
	err := a.h.shipOut(ctx, a.ev.ship, shipStep{
		start: func(r Resource) error {
			var err error
			a.with(func() { err = a.start(item(r)) })
			return err
		},
		done: func(r Resource) { a.with(func() { a.done(item(r)) }) },
		fail: func(r Resource, reason Reason, err error) {
			a.with(func() {
				a.reason = reason
				a.fail(item(r), reason, err)
			})
		},
	})
	return err
}

// removeFile takes away a file that is gone from the project, if it is still the
// one the plan saw. One that changed since is left, and is named next time.
func (h *Host) removeFile(target *os.Root, f shipFile) error {
	have, err := h.hashFile(target, f.stack, f.rel)
	if err != nil || have != f.host {
		return fmt.Errorf("%s changed while the deploy ran; it was left as it was", f.rel)
	}
	if err := target.Remove(f.rel); err != nil {
		return fmt.Errorf("%s could not be removed", f.rel)
	}
	if d, err := target.Open(path.Dir(f.rel)); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

// keepOwner gives the file to the owner of the one it is to replace, whom
// somebody chose on the host: a container that is not root may read it as them.
func keepOwner(target *os.Root, rel string, old fs.FileInfo) error {
	made, err := target.Lstat(rel)
	if err != nil {
		return err
	}
	now, ok := made.Sys().(*syscall.Stat_t)
	was, known := old.Sys().(*syscall.Stat_t)
	if !ok || !known || now.Uid == was.Uid && now.Gid == was.Gid {
		return nil
	}
	return target.Lchown(rel, int(was.Uid), int(was.Gid))
}

// replaceFile writes one file beside its place and renames it over. It checks
// the file once more first: only what the plan saw is replaced.
func (h *Host) replaceFile(upload, target *os.Root, f shipFile) error {
	changed := false
	info, err := plain(target, f.rel)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		changed = f.verb != VerbCreate
	case err != nil || !info.Mode().IsRegular() || f.verb == VerbCreate:
		changed = true
	default:
		have, herr := h.hashFile(target, f.stack, f.rel)
		changed = herr != nil || have != f.host
	}
	if changed {
		// The plan was checked, so this is not a refusal before a change: earlier
		// files of this run may be written.
		return &Error{Reason: ReasonBindConflict, Detail: f.rel + " changed while the deploy ran; it was left as it was, and earlier files may have been written. Move or delete it to let the deploy put its file there"}
	}
	dir := path.Dir(f.rel)
	if err := target.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("the folder for %s could not be made", f.rel)
	}
	in, err := upload.Open(f.rel)
	if err != nil {
		return fmt.Errorf("%s cannot be read from the project", f.rel)
	}
	defer in.Close()
	tmpName := path.Join(dir, fmt.Sprintf(".dill-ship-%s", hex.EncodeToString(randomBytes())))
	out, err := target.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("%s could not be written", f.rel)
	}
	cleanup := func() { _ = target.Remove(tmpName) }
	if _, err = io.Copy(out, in); err == nil {
		err = coordination.Sync(out)
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		cleanup()
		return fmt.Errorf("%s could not be written", f.rel)
	}
	if info != nil {
		if err := keepOwner(target, tmpName, info); err != nil {
			cleanup()
			return fmt.Errorf("%s belongs to another user, and the agent may not leave the new one to them; it was left as it was", f.rel)
		}
	}
	// Readable by the services, never writable by group or others.
	if err := target.Chmod(tmpName, (f.mode|0o400)&^0o022); err != nil {
		cleanup()
		return fmt.Errorf("%s could not be written", f.rel)
	}
	if err := target.Rename(tmpName, f.rel); err != nil {
		cleanup()
		return fmt.Errorf("%s could not be written", f.rel)
	}
	if d, err := target.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

func randomBytes() []byte {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return b
}
