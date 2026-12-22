package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/legacybroker"
	"github.com/umayr/brine/internal/secretbindings"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
)

// localInventory is what a read-only look at this machine's stacks needs. Each
// source may be nil when it could not be opened; the report then says which
// check did not run.
type localInventory struct {
	// stacks lists the readable stacks and the names of those that are not.
	stacks    func() ([]*store.Stack, []string, error)
	protected func(stack string) (bool, error)
	// secretRecord reports whether the retired strict-secret state records the
	// stack as secret-enabled; nil when there is no such state.
	secretRecord func(stack string) (bool, error)
	// containers lists the engine's containers.
	containers func(ctx context.Context) ([]engine.ContainerInfo, error)
	// bindSources lists the host paths a container bind mounts; nil when it
	// cannot be asked.
	bindSources func(ctx context.Context, id string) ([]string, error)
	// dataDir is Brine's data directory, where the agent keeps a stack's data.
	dataDir string
	// confined evaluates the stack's recipe as an agent does, inside its own
	// folder. It reports whether the recipe reaches outside it.
	confined func(ctx context.Context, stack *store.Stack) (outside bool, err error)
}

// outsideRoot is the words Pkl uses when a recipe reads a file outside the
// folder it was given.
const outsideRoot = "not within the root directory"

// Exit statuses of the inventory: incomplete wins over findings.
const (
	inventoryClear      = 0
	inventoryIncomplete = 1
	inventoryFindings   = 2
)

// exitStatus is an exit status that run returns without an error message.
type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// Fixed words of the inventory's findings.
const (
	reasonBroker  = "it uses the retired secret broker, so the agent refuses to plan or deploy it"
	fixBroker     = "Migrate it off the broker, or remove it, from its Variables tab"
	reasonOutside = "its recipe reads outside its folder; the agent evaluates only that folder, so validate, plan and deploy fail there"
	fixOutside    = "Move the file it reads into the stack's folder (for a Git stack, its subfolder) and import it from there"
	// The agent refuses Stop, Down and Teardown of such a stack too, until a
	// person reviews one with the labels acknowledged on the stack page.
	fixLabelled = "Take it down from the stack page: Stop, Down and Teardown each offer a review that acknowledges those labels, and ask for the stack's name. Brine does not clean up the broker's registrations or any secret store, and a down is refused if the project has down hooks. Then plan and deploy it again, so its containers are made without that label"
	// A stack that also has the retired record keeps being refused after the
	// removal, so its fix is the record's.
	fixLabelledWithRecord = "Take it down from the stack page: Stop, Down and Teardown each offer a review that acknowledges those labels, and ask for the stack's name. Brine does not clean up the broker's registrations or any secret store, and a down is refused if the project has down hooks. The retired strict-secret record, listed above, stays after the removal and still keeps Brine from deploying it again: see that finding's fix"
	reasonLabelFmt        = "container %s carries %s, so the agent refuses to deploy over it as managed by the broker or strict secrets"
	// The legacy secret gate's other refusals, which leave no label to see.
	reasonRecord     = "Brine's retired strict-secret state still records it as secret-enabled, so the agent refuses to plan, deploy, start, restart or tear it down, even with no containers"
	fixRecord        = "Brine offers no way to clear that record yet. Stop and Down still work. Keep the stack as it is until a reviewed removal of the record is available, or create it again under a new name, which has no record"
	reasonUnknownFmt = "container %s is not labelled as one of its Dill services (dill.managed, dill.stack and dill.service), so its secret history is unknown and the agent refuses to plan, deploy, start, restart or tear it down"
	fixUnknownFmt    = "Find out what made container %s. If it is not this stack's, remove it or recreate it without the dill.stack label; then plan again"
)

// collect finds what would be refused or behave differently once local stacks
// use Brine's own agent. It keeps names and reasons only: no variable value,
// secret path or file content. Unchecked names each check that could not run.
func (in localInventory) collect(ctx context.Context) web.LocalInventory {
	var inv web.LocalInventory
	incomplete := func(format string, args ...any) {
		inv.Unchecked = append(inv.Unchecked, fmt.Sprintf(format, args...))
	}
	stacks, unreadable, err := in.stacks()
	if err != nil {
		incomplete("the stacks, which cannot be read")
		return inv
	}
	for _, name := range unreadable {
		incomplete("stack %s, which cannot be read", name)
	}
	var local []*store.Stack
	for _, s := range stacks {
		if s.Host == "" {
			local = append(local, s)
		}
	}
	sort.Slice(local, func(i, j int) bool { return local[i].Name < local[j].Name })

	var containers []engine.ContainerInfo
	haveContainers := false
	if in.containers != nil {
		if containers, err = in.containers(ctx); err != nil {
			incomplete("containers labelled for the broker or strict secrets, because the engine does not answer")
		} else {
			haveContainers = true
		}
	}
	say := func(stack, kind, reason, fix string) {
		inv.Findings = append(inv.Findings, web.LocalInventoryFinding{Stack: stack, Kind: kind, Reason: reason, Fix: fix})
	}
	for _, s := range local {
		hasRecord, unreadable := false, false
		if in.protected != nil {
			if protected, err := in.protected(s.Name); err != nil {
				unreadable = true
				incomplete("whether %s uses the retired secret broker, which is unreadable", s.Name)
			} else if protected {
				say(s.Name, "refused", reasonBroker, fixBroker)
			}
		}
		if in.secretRecord != nil {
			if enabled, err := in.secretRecord(s.Name); err != nil {
				unreadable = true
				incomplete("whether %s has a retired strict-secret record, which is unreadable", s.Name)
			} else if enabled {
				hasRecord = true
				say(s.Name, "refused", reasonRecord, fixRecord)
			}
		}
		if haveContainers {
			for _, c := range containers {
				if c.Stack != s.Name {
					continue
				}
				var labels []string
				for k := range c.Labels {
					if k == "dill.secret-enabled" || strings.HasPrefix(k, "dill.broker") {
						labels = append(labels, k)
					}
				}
				if len(labels) == 0 {
					if c.Labels["dill.managed"] != "true" || c.Labels["dill.stack"] != s.Name || c.Labels["dill.service"] == "" {
						say(s.Name, "refused", fmt.Sprintf(reasonUnknownFmt, containerName(c)), fmt.Sprintf(fixUnknownFmt, containerName(c)))
					}
					continue
				}
				sort.Strings(labels)
				say(s.Name, "refused", fmt.Sprintf(reasonLabelFmt, containerName(c), strings.Join(labels, ", ")), labelledFix(hasRecord, unreadable))
			}
		}
		if haveContainers && in.bindSources != nil {
			in.dataInOwnFolder(ctx, s, containers, say, incomplete)
		}
		if in.confined == nil {
			continue
		}
		outside, err := in.confined(ctx, s)
		switch {
		case err != nil:
			incomplete("whether the recipe of %s stays inside its folder (%v)", s.Name, err)
		case outside:
			say(s.Name, "differs", reasonOutside, fixOutside)
		}
	}
	return inv
}

// report writes the inventory, one finding or unchecked check a line, and
// returns the exit status: inventoryClear for nothing to report,
// inventoryFindings for findings, and inventoryIncomplete when a check could not
// run, which wins over findings.
func (in localInventory) report(ctx context.Context, out io.Writer) int {
	inv := in.collect(ctx)
	for _, u := range inv.Unchecked {
		fmt.Fprintf(out, "could not check: %s\n", u)
	}
	for _, f := range inv.Findings {
		fmt.Fprintf(out, "%s: %s: %s. Fix: %s.\n", f.Stack, f.Kind, f.Reason, f.Fix)
	}
	complete := len(inv.Unchecked) == 0
	switch {
	case len(inv.Findings) == 0 && complete:
		fmt.Fprintln(out, "nothing would change")
	case len(inv.Findings) == 0:
		fmt.Fprintln(out, "no finding, but the inventory is incomplete")
	}
	switch {
	case !complete:
		return inventoryIncomplete
	case len(inv.Findings) > 0:
		return inventoryFindings
	}
	return inventoryClear
}

const (
	reasonDataFmt = "container %s keeps %s in the stack's own folder, where it bound it before; Brine's own agent now binds the stack's folders in %s, so the next plan is refused until the data is there"
	fixDataFmt    = "Stop the container, move the data, then plan and deploy again: %s"
)

// dataInOwnFolder reports the bind mounts of a local stack's containers that
// point into the stack's own folder at something that is not part of its
// source: the data a container keeps there. Brine's own agent binds a stack's
// folders in its own place now, and Dill refuses to move a container's bind
// from a place that holds data to one that is empty, so a person moves it.
func (in localInventory) dataInOwnFolder(ctx context.Context, s *store.Stack, containers []engine.ContainerInfo, say func(stack, kind, reason, fix string), incomplete func(string, ...any)) {
	entry := filepath.FromSlash(s.EffectiveEntrypoint())
	root, ok := strings.CutSuffix(s.PklPath, string(filepath.Separator)+entry)
	if !ok || !filepath.IsAbs(root) || in.dataDir == "" {
		return
	}
	data, err := filepath.Abs(in.dataDir)
	if err != nil {
		return
	}
	home := filepath.Join(data, "local-agent", "stacks", s.Name)
	seen := map[string]bool{}
	for _, c := range containers {
		if c.Stack != s.Name {
			continue
		}
		sources, err := in.bindSources(ctx, c.ID)
		if err != nil {
			incomplete("the bind mounts of container %s of %s (%v)", containerName(c), s.Name, err)
			continue
		}
		for _, src := range sources {
			rel, err := filepath.Rel(root, src)
			if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || seen[rel] {
				continue
			}
			info, err := os.Lstat(src)
			if errors.Is(err, fs.ErrNotExist) {
				continue // nothing to move
			}
			if err != nil {
				incomplete("whether %s of %s holds data (%v)", rel, s.Name, err)
				continue
			}
			// What is in the project is copied, not moved, so the project keeps
			// its file; the rest is the container's data and is moved.
			verb := "mv"
			switch {
			case info.IsDir():
				if entries, err := os.ReadDir(src); err == nil && len(entries) == 0 {
					continue // nothing to move
				}
				if s.Git != nil {
					verb = "cp -a" // a checkout's folder holds tracked files too
					break
				}
				// A folder of a workspace that holds files of the project is
				// not moved: Brine ships those where they are. Only what a
				// container put there is.
				if held, ok := sourceBelow(s, src, rel); ok {
					movable, err := movableBelow(src, rel, held)
					if err != nil {
						incomplete("what %s of %s holds (%v)", rel, s.Name, err)
						continue
					}
					if len(movable) == 0 {
						continue // only the project's files are there
					}
					seen[rel] = true
					say(s.Name, "differs", fmt.Sprintf(reasonDataFmt, containerName(c), rel, home), fmt.Sprintf(fixDataFmt, mixedFolderFix(root, home, rel, movable, held)))
					continue
				}
			case strings.HasSuffix(rel, ".pkl") || slices.Contains(s.SourceFiles, rel):
				continue // a file of the workspace is the project's copy, which is shipped as it is
			case s.Git != nil:
				tracked, err := gitTracks(ctx, root, rel)
				if err != nil {
					incomplete("whether %s of %s is tracked by Git (%v)", rel, s.Name, err)
					continue
				}
				if tracked {
					continue // the checkout's copy is the project's, which is shipped as it is
				}
			}
			seen[rel] = true
			dest := filepath.Join(home, rel)
			command := "mkdir -p " + shellQuote(filepath.Dir(dest)) + " && " + verb + " " + shellQuote(src) + " " + shellQuote(dest)
			if verb == "cp -a" {
				command += "; then remove the untracked data from the checkout (preview with git -C " + shellQuote(root) + " clean -ndx -- " + shellQuote(rel) + ", delete with -fdx instead of -ndx; a data folder is usually ignored by Git)"
			}
			fix := fmt.Sprintf(fixDataFmt, command+" (if "+dest+" already exists, remove it first when it is empty)")
			say(s.Name, "differs", fmt.Sprintf(reasonDataFmt, containerName(c), rel, home), fix)
		}
	}
}

// sourceBelow returns the files of the project that a workspace stack keeps
// below the folder src (rel): the files its editor made, and any Pkl file there
// is, at any depth.
func sourceBelow(s *store.Stack, src, rel string) (map[string]bool, bool) {
	held := map[string]bool{}
	for _, f := range s.SourceFiles {
		if strings.HasPrefix(f, rel+"/") {
			held[f] = true
		}
	}
	_ = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && store.IsPklFile(d.Name()) {
			if r, e := filepath.Rel(src, p); e == nil {
				held[rel+"/"+filepath.ToSlash(r)] = true
			}
		}
		return nil
	})
	return held, len(held) > 0
}

// movableBelow lists, as paths relative to the stack, what is in the folder dir
// (rel) that is not the project's: whole entries that hold none of held, and
// inside a folder that holds some, the same for its entries. A Pkl file is the
// project's.
func movableBelow(dir, rel string, held map[string]bool) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		p := rel + "/" + e.Name()
		below := false
		for f := range held {
			if f == p || strings.HasPrefix(f, p+"/") {
				below = true
				break
			}
		}
		switch {
		case held[p] || !e.IsDir() && store.IsPklFile(e.Name()):
		case e.IsDir() && below:
			more, err := movableBelow(filepath.Join(dir, e.Name()), p, held)
			if err != nil {
				return nil, err
			}
			out = append(out, more...)
		case e.IsDir():
			if sub, err := os.ReadDir(filepath.Join(dir, e.Name())); err == nil && len(sub) == 0 {
				continue
			}
			out = append(out, p)
		default:
			out = append(out, p)
		}
	}
	return out, nil
}

const maxListedMoves = 20

// mixedFolderFix says how to move what a container keeps in a folder that also
// holds files of the project: those stay, and Brine ships them.
func mixedFolderFix(root, home, rel string, movable []string, held map[string]bool) string {
	text := "the folder " + rel + " also holds files of the project, which stay where they are and are shipped by Brine; move only what a container keeps in it, and copy the project's files into the new folder as the starting point Brine then keeps up to date (Dill compares the old and the new folder before Brine ships them)"
	if len(movable) > maxListedMoves {
		return text + " (" + fmt.Sprint(len(movable)) + " entries; list them with ls -la " + shellQuote(filepath.Join(root, filepath.FromSlash(rel))) + ", move each one that is not a file of the project into the same place below " + shellQuote(home) + ", and cp -p each file of the project there too)"
	}
	// One mkdir for every folder the moves and copies need, then each move and
	// copy.
	dirs := map[string]bool{}
	var steps []string
	for _, p := range movable {
		dest := filepath.Join(home, filepath.FromSlash(p))
		dirs[filepath.Dir(dest)] = true
		steps = append(steps, "mv "+shellQuote(filepath.Join(root, filepath.FromSlash(p)))+" "+shellQuote(dest))
	}
	for _, p := range slices.Sorted(maps.Keys(held)) {
		dest := filepath.Join(home, filepath.FromSlash(p))
		dirs[filepath.Dir(dest)] = true
		steps = append(steps, "cp -p "+shellQuote(filepath.Join(root, filepath.FromSlash(p)))+" "+shellQuote(dest))
	}
	mkdir := "mkdir -p"
	for _, d := range slices.Sorted(maps.Keys(dirs)) {
		mkdir += " " + shellQuote(d)
	}
	return text + ": " + mkdir + " && " + strings.Join(steps, " && ") + " (run it once: it makes the folders it needs, and the new folder should be empty or missing first)"
}

// gitTracks reports whether Git tracks a path of a checkout: a read-only look,
// where Git's exit status 1 says it does not.
func gitTracks(ctx context.Context, dir, rel string) (bool, error) {
	cmd := exec.CommandContext(ctx, "git", "--literal-pathspecs", "-C", dir, "ls-files", "--error-unmatch", "--", rel)
	err := cmd.Run()
	var failure *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &failure) && failure.ExitCode() == 1:
		return false, nil
	}
	return false, err
}

// shellQuote quotes a path for a POSIX shell.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func containerName(c engine.ContainerInfo) string {
	name := strings.TrimPrefix(c.Name, "/")
	if name == "" {
		return c.ID
	}
	return name
}

// runLocalAgentInventory prints the inventory for the data directory and
// engine in cfg and exits without starting Brine. It changes nothing: it
// creates no folder, takes no lock of Brine's or of the agent, and never opens
// the agent's state or Dill's host package. Evaluating recipes runs Pkl, as
// validating them does, with a cache that is removed afterwards.
func runLocalAgentInventory(cfg *config.Config, out io.Writer) error {
	if err := normalizeDataDir(cfg); err != nil {
		return err
	}
	st, err := store.OpenReadOnly(cfg.DataDir)
	if err != nil {
		return err
	}
	var containers func(context.Context) ([]engine.ContainerInfo, error)
	var bindSources func(context.Context, string) ([]string, error)
	docker, err := engine.NewDockerEngineWithHost(effectiveEngineHost(cfg))
	if err == nil {
		defer docker.Close()
		containers, bindSources = docker.ListContainers, docker.BindSources
	} else {
		containers = func(context.Context) ([]engine.ContainerInfo, error) { return nil, err }
	}
	cache, err := os.MkdirTemp("", "brine-inventory-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(cache)
	// The retired strict-secret state, read only; none is none to check.
	var secretRecord func(string) (bool, error)
	switch state, err := openSecretState(cfg.DataDir, false); {
	case err != nil:
		secretRecord = func(string) (bool, error) { return false, err }
	case state != nil:
		defer state.Close()
		secretRecord = func(stack string) (bool, error) { return state.SecretEnabled(secretbindings.DeploymentID(stack)) }
	}
	in, closeInventory := openLocalInventory(cfg.DataDir, st, containers, bindSources, secretRecord, cache)
	defer closeInventory()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	switch status := in.report(ctx, out); status {
	case inventoryClear:
		return nil
	default:
		return exitStatus(status)
	}
}

// openLocalInventory gathers the inventory's sources: the stacks, the retired
// broker's state opened read-only, the engine's containers and Pkl with cache.
// The returned func closes what it opened.
func openLocalInventory(dataDir string, st *store.FSStore, containers func(context.Context) ([]engine.ContainerInfo, error), bindSources func(context.Context, string) ([]string, error), secretRecord func(string) (bool, error), cache string) (localInventory, func()) {
	in := localInventory{stacks: st.ListReadable, containers: containers, bindSources: bindSources, dataDir: dataDir, secretRecord: secretRecord}
	closer := func() {}
	records := legacybroker.Open(dataDir)
	if state, err := legacybroker.OpenStateReadOnly(dataDir, records); err == nil {
		closer = func() { state.Close() }
		in.protected = state.Protected
	} else {
		in.protected = func(string) (bool, error) { return false, err }
	}
	in.confined = confinedCheck(dataDir, st, cache)
	return in, closer
}

// startLocalInventory looks, once in the background, for local stacks that
// Brine's own agent refuses or handles differently, then logs each finding with
// its fix and hands the result to the pages. closeSources, if set, runs once the
// look is over. The returned func stops the look if it is still going, as Brine
// is leaving however it leaves, and waits for it.
func startLocalInventory(ctx context.Context, in localInventory, closeSources func(), note func(web.LocalInventory), logf func(string, ...any), now func() time.Time) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if closeSources != nil {
			defer closeSources()
		}
		ctx, cancelTimeout := context.WithTimeout(ctx, 5*time.Minute)
		defer cancelTimeout()
		inv := in.collect(ctx)
		if errors.Is(ctx.Err(), context.Canceled) {
			return // Brine is stopping
		}
		inv.Checked = now()
		for _, u := range inv.Unchecked {
			logf("local stacks through Brine's own agent: could not check %s", u)
		}
		for _, f := range inv.Findings {
			logf("local stacks through Brine's own agent: stack %q %s: %s. Fix: %s.", f.Stack, f.Kind, f.Reason, f.Fix)
		}
		if len(inv.Findings) == 0 && len(inv.Unchecked) == 0 {
			logf("local stacks through Brine's own agent: nothing is refused or handled differently")
		}
		note(inv)
	}()
	return func() {
		cancel()
		<-done
	}
}

// confinedCheck evaluates a stack's recipe the way an agent does, with its own
// folder as the only readable root. It reads the stack's variables only if
// Brine has already made their folder.
func confinedCheck(dataDir string, st store.StackStore, cache string) func(context.Context, *store.Stack) (bool, error) {
	// Variables are read only if their folder exists. A folder that cannot be
	// opened leaves every recipe unchecked: evaluating without its variables
	// could stop before the read that matters.
	var vars *configvars.Store
	varsUnreadable := false
	if _, err := os.Lstat(filepath.Join(dataDir, "config-variables")); err == nil {
		if vars, err = configvars.New(dataDir, st); err != nil {
			vars, varsUnreadable = nil, true
		}
	} else if !os.IsNotExist(err) {
		varsUnreadable = true
	}
	var pklErr error
	pkl, err := exec.LookPath("pkl")
	if err == nil {
		pkl, err = filepath.Abs(pkl)
	}
	if err != nil {
		pklErr = errors.New("pkl is not installed")
	}
	return func(ctx context.Context, s *store.Stack) (bool, error) {
		if varsUnreadable {
			return false, errors.New("its variables are unreadable")
		}
		if pklErr != nil {
			return false, pklErr
		}
		var variables map[string]string
		if vars != nil {
			var err error
			if variables, err = vars.Effective(s.Name); err != nil {
				return false, errors.New("its variables are unreadable")
			}
		}
		recipe := host.Recipe{Root: filepath.Dir(s.PklPath), Entrypoint: filepath.Base(s.PklPath), Variables: variables}
		result, err := host.Validate(ctx, host.ValidateOptions{PklPath: pkl, PklCacheDir: cache, Stack: s.Name}, recipe, nil)
		if err != nil {
			return false, errors.New("Dill could not evaluate it")
		}
		if result.Valid {
			return false, nil
		}
		for _, d := range result.Diagnostics {
			if strings.Contains(d.Message, outsideRoot) {
				return true, nil
			}
		}
		if strings.Contains(result.Detail, outsideRoot) {
			return true, nil
		}
		// Invalid for another reason: that is the editor's to report, and it
		// would fail the same way through the dill program.
		return false, nil
	}
}

// fixUnreadable is added when the stack's secret state cannot be read: that, not
// the labels, is what refuses the acknowledging review until it is readable.
const fixUnreadable = ". Brine cannot read this stack's secret state (see what could not be checked), and while it cannot, those reviews are refused too"

// labelledFix is the fix for a labelled stack: the record's when it has one too,
// and the unreadable state's when that is what blocks the review.
func labelledFix(hasRecord, unreadable bool) string {
	fix := fixLabelled
	if hasRecord {
		fix = fixLabelledWithRecord
	}
	if unreadable {
		fix += fixUnreadable
	}
	return fix
}
