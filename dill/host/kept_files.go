package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// What an Up with [Request.Rollback] keeps of the bound files it replaces, so
// that they go back with the previous containers. The content is copied into
// the state folder before the first file is written, and the record of it is
// what says that such an update is running or was interrupted: it is removed
// when the update has succeeded, when the files are back, and by a [Recover].

// keepMaxBytes bounds the previous content one request keeps.
const keepMaxBytes = 64 << 20

// keptFile is one file an update changes. Blob is empty for a file it creates,
// which a rollback removes again.
type keptFile struct {
	Rel  string `json:"rel"`
	Blob string `json:"blob,omitempty"` // the previous content, beside the record
	Sum  string `json:"sum,omitempty"`  // keyed digest of the previous content
	New  string `json:"new,omitempty"`  // keyed digest of what the update writes; empty if it removes
	Mode uint32 `json:"mode,omitempty"`
	UID  int    `json:"uid"`
	GID  int    `json:"gid"`
	// Entry is what the record of shipped files had of it.
	Entry *bindEntry `json:"entry,omitempty"`
}

// keptRecord is the files one request keeps for one stack.
type keptRecord struct {
	Version   int        `json:"version"`
	Stack     string     `json:"stack"`
	RequestID string     `json:"request"`
	BindRoot  string     `json:"bindRoot"`
	Files     []keptFile `json:"files"`
	// Containers are the services that bind a changed file, with the container
	// each had: one that an interrupted update did not set aside is restarted
	// when the files are put back.
	Containers map[string]string `json:"containers,omitempty"`
}

func (h *Host) keptDir(stack string) string { return keptDirIn(h.stateDir, stack) }

func keptDirIn(stateDir, stack string) string {
	sum := sha256.Sum256([]byte(stack))
	return filepath.Join(stateDir, "bindkept", hex.EncodeToString(sum[:16]))
}

// KeepsFiles reports whether the state folder holds bound files that an update
// of the stack with [Request.Rollback] replaced and has not settled. Putting
// its previous containers back without a [Recover] of the host that keeps them
// would start them on the new files.
func KeepsFiles(stateDir, stack string) (bool, error) {
	_, err := os.Lstat(filepath.Join(keptDirIn(stateDir, stack), "record.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// readKept returns nil when nothing is kept for the stack. A record that cannot
// be read is an error: it is never taken as there being none.
func (h *Host) readKept(stack string) (*keptRecord, error) {
	data, err := os.ReadFile(filepath.Join(h.keptDir(stack), "record.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var rec keptRecord
	if err != nil || json.Unmarshal(data, &rec) != nil || rec.Version != 1 || rec.Stack != stack {
		return nil, &Error{Reason: ReasonStateUnavailable, Detail: "the record of files kept for a rollback cannot be read"}
	}
	for _, f := range rec.Files {
		if !filepath.IsLocal(f.Rel) || f.Blob != "" && filepath.Base(f.Blob) != f.Blob {
			return nil, &Error{Reason: ReasonStateUnavailable, Detail: "the record of files kept for a rollback cannot be read"}
		}
	}
	return &rec, nil
}

// checkKept refuses a stack whose files an update with rollback still keeps.
func (h *Host) checkKept(stack string) error {
	rec, err := h.readKept(stack)
	if err != nil {
		return err
	}
	if rec != nil {
		return &Error{Reason: ReasonUpdateInterrupted, Detail: "an update that can be rolled back is running or was interrupted after it changed bound files; if no update is running, settle it with recover"}
	}
	return nil
}

// keepFiles copies what the plan replaces or removes into the state folder and
// records it. It changes nothing in BindRoot. A file that is no longer the one
// the plan saw, or cannot be read, is an error, and nothing is kept.
func (h *Host) keepFiles(p *shipPlan) (err error) {
	rec := keptRecord{Version: 1, Stack: p.stack, RequestID: p.keepFor, BindRoot: p.bindRoot, Containers: p.containers}
	for _, f := range p.all() {
		if f.verb == VerbCreate || f.verb == VerbUpdate || f.verb == VerbRemove {
			kept := keptFile{Rel: f.rel}
			if entry, ok := p.ledger.Files[f.rel]; ok {
				kept.Entry = &entry
			}
			if f.verb != VerbRemove {
				kept.New = f.sum
			}
			rec.Files = append(rec.Files, kept)
		}
	}
	if len(rec.Files) == 0 {
		return nil
	}
	dir := h.keptDir(p.stack)
	// Blobs without a record are what an earlier attempt left.
	if err := os.RemoveAll(dir); err != nil {
		return errors.New("the folder for kept files cannot be cleared")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return errors.New("the folder for kept files cannot be made")
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dir)
		}
	}()
	target, err := os.OpenRoot(p.bindRoot)
	if err != nil {
		return errors.New("BindRoot cannot be read")
	}
	defer target.Close()
	var total int64
	for i := range rec.Files {
		kept := &rec.Files[i]
		var planned shipFile
		for _, f := range p.all() {
			if f.rel == kept.Rel {
				planned = f
			}
		}
		if planned.verb == VerbCreate {
			continue
		}
		kept.Blob, kept.Sum = strconv.Itoa(i), planned.host
		n, err := h.keepFile(target, p.stack, filepath.Join(dir, kept.Blob), kept, keepMaxBytes-total)
		if err != nil {
			return err
		}
		total += n
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return errors.New("the record of kept files cannot be written")
	}
	tmp := filepath.Join(dir, ".record")
	if err := writeSynced(tmp, data); err != nil || os.Rename(tmp, filepath.Join(dir, "record.json")) != nil || syncDirectory(dir) != nil {
		return errors.New("the record of kept files cannot be written")
	}
	return nil
}

func writeSynced(name string, data []byte) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = coordination.Sync(f)
	}
	return errors.Join(err, f.Close())
}

// keepFile copies one file of BindRoot to blob, with its owner and mode, and
// checks that it is the content the plan saw. It copies at most limit bytes.
func (h *Host) keepFile(target *os.Root, stack, blob string, kept *keptFile, limit int64) (int64, error) {
	changed := fmt.Errorf("%s changed while the deploy ran, so its previous content could not be kept; nothing was changed", kept.Rel)
	if _, err := plain(target, kept.Rel); err != nil {
		return 0, changed
	}
	in, _, err := openPlain(target, kept.Rel)
	if err != nil {
		return 0, changed
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return 0, changed
	}
	kept.Mode = uint32(info.Mode().Perm())
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		kept.UID, kept.GID = int(st.Uid), int(st.Gid)
	} else {
		kept.UID, kept.GID = -1, -1
	}
	out, err := os.OpenFile(blob, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, fmt.Errorf("the previous content of %s could not be kept", kept.Rel)
	}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, sum), io.LimitReader(in, limit+1))
	if err == nil {
		err = coordination.Sync(out)
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		return 0, fmt.Errorf("the previous content of %s could not be kept", kept.Rel)
	case n > limit:
		return 0, fmt.Errorf("the previous content of the changed files is more than %d MiB, which is more than is kept for a rollback", keepMaxBytes>>20)
	case h.keyed(stack, kept.Rel, hex.EncodeToString(sum.Sum(nil))) != kept.Sum:
		return 0, changed
	}
	return n, nil
}

// restoreKept puts the kept files back as they were, with their owner and mode,
// removes the files the update created, and gives the record of shipped files
// what it had of them. It then forgets what was kept. It returns what it did to
// each file it changed, by path. A file that is neither as the update left it
// nor as it was before is not touched, and is an error: the record stays. Done
// twice, or after a part of it, it does the rest.
func (h *Host) restoreKept(rec *keptRecord) (map[string]string, error) {
	done, err := h.restoreKeptFiles(rec)
	if err != nil {
		return done, err
	}
	return done, h.dropKept(rec.Stack)
}

// restoreKeptFiles is restoreKept that leaves what was kept, for a recover that
// still has containers to settle.
func (h *Host) restoreKeptFiles(rec *keptRecord) (map[string]string, error) {
	done := map[string]string{}
	target, err := os.OpenRoot(rec.BindRoot)
	if err != nil {
		return done, errors.New("BindRoot cannot be read")
	}
	defer target.Close()
	dir := h.keptDir(rec.Stack)
	var errs []error
	for _, f := range rec.Files {
		have, exists := "", false
		switch info, err := plain(target, f.Rel); {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil || !info.Mode().IsRegular():
			errs = append(errs, fmt.Errorf("%s is no longer a plain file; it was left as it is", f.Rel))
			continue
		default:
			if have, err = h.hashFile(target, rec.Stack, f.Rel); err != nil {
				errs = append(errs, fmt.Errorf("%s cannot be read; it was left as it is", f.Rel))
				continue
			}
			exists = true
		}
		switch {
		case f.Blob == "":
			// Created by the update. One that was changed since is not Dill's to
			// remove; the next deploy names it.
			if exists && have == f.New {
				if err := target.Remove(f.Rel); err != nil {
					errs = append(errs, fmt.Errorf("%s could not be removed", f.Rel))
					continue
				}
				done[f.Rel] = "the update created it; it is removed again"
			}
		case exists && have == f.Sum:
			// Never replaced, or already back.
		case exists && have != f.New:
			errs = append(errs, fmt.Errorf("%s was changed while the update ran; it was left as it is", f.Rel))
		default:
			if err := h.putBack(target, rec.Stack, filepath.Join(dir, f.Blob), f); err != nil {
				errs = append(errs, err)
				continue
			}
			done[f.Rel] = "the previous file is back"
		}
	}
	if err := errors.Join(errs...); err != nil {
		return done, err
	}
	ledger, err := h.readLedger(rec.Stack)
	if err != nil {
		return done, err
	}
	for _, f := range rec.Files {
		if f.Entry != nil {
			ledger.Files[f.Rel] = *f.Entry
		} else {
			delete(ledger.Files, f.Rel)
		}
	}
	return done, h.writeLedger(ledger)
}

// putBack writes the kept content of f beside its place, checks it, gives it
// the owner and mode it had and renames it over.
func (h *Host) putBack(target *os.Root, stack, blob string, f keptFile) error {
	failed := fmt.Errorf("the previous content of %s could not be put back", f.Rel)
	in, err := os.Open(blob)
	if err != nil {
		return failed
	}
	defer in.Close()
	dir := path.Dir(f.Rel)
	if err := target.MkdirAll(dir, 0o755); err != nil {
		return failed
	}
	tmp := path.Join(dir, ".dill-ship-"+hex.EncodeToString(randomBytes()))
	out, err := target.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return failed
	}
	sum := sha256.New()
	if _, err = io.Copy(io.MultiWriter(out, sum), in); err == nil {
		err = coordination.Sync(out)
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && h.keyed(stack, f.Rel, hex.EncodeToString(sum.Sum(nil))) != f.Sum {
		err = failed
	}
	if err == nil && f.UID >= 0 {
		err = target.Lchown(tmp, f.UID, f.GID)
	}
	if err == nil {
		err = target.Chmod(tmp, fs.FileMode(f.Mode))
	}
	if err == nil {
		err = target.Rename(tmp, f.Rel)
	}
	if err != nil {
		_ = target.Remove(tmp)
		return failed
	}
	if d, err := target.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

// dropKept forgets what was kept for a stack. The record goes first: without
// it the copies mean nothing.
func (h *Host) dropKept(stack string) error {
	dir := h.keptDir(stack)
	if err := os.Remove(filepath.Join(dir, "record.json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return &Error{Reason: ReasonStateUnavailable, Detail: "the record of files kept for a rollback cannot be removed"}
	}
	_ = syncDirectory(dir)
	_ = os.RemoveAll(dir)
	return nil
}

// restoreFiles puts back what this request kept, and says so of each file. It
// is what Deploy calls before it starts a previous container again.
func (a *applyRun) restoreFiles(context.Context) error {
	rec, err := a.h.readKept(a.stack)
	if err != nil {
		return err
	}
	if rec == nil || rec.RequestID != a.req.RequestID {
		return nil
	}
	if applyHook != nil {
		applyHook("restoring files")
	}
	back, err := a.h.restoreKept(rec)
	a.with(func() {
		for rel, what := range back {
			if it := a.byKey[key(File, rel)]; it != nil {
				it.res.State, it.res.Reason, it.res.Detail = ResourceRestored, "", what
			}
		}
		a.save()
	})
	return err
}

// settleFiles ends what an Up with rollback kept. After a success it is
// forgotten. After a failure the files go back when the containers are seen to
// be the ones the plan read, with none set aside: Deploy put them back, or
// never came to replace one. In every other case the record stays, the stack is
// an interrupted update, and a [Recover] settles files and containers together.
func (a *applyRun) settleFiles(ctx context.Context, err error) error {
	var started, unsure bool
	a.with(func() { started, unsure = a.started, a.unknown || a.saveErr != nil })
	if !started || !a.req.Request.Rollback {
		return err
	}
	rec, rerr := a.h.readKept(a.stack)
	if rerr != nil || rec == nil || rec.RequestID != a.req.RequestID {
		return err
	}
	if err == nil {
		// One that cannot be removed leaves the stack to a recover, which keeps
		// the current containers and files.
		_ = a.h.dropKept(a.stack)
		return nil
	}
	var incomplete *core.RollbackError
	var panicked *dag.PanicError
	if unsure || errors.As(err, &incomplete) || errors.As(err, &panicked) {
		return err
	}
	c, cancel := detached(ctx, changeDeadline)
	defer cancel()
	engine, cerr := a.h.connect(c)
	if cerr != nil {
		return err
	}
	defer engine.Close()
	if found, ferr := dag.FindPrevious(c, engine, a.stack); ferr != nil || len(found) > 0 {
		return err
	}
	for _, was := range a.live {
		id, ierr := orchestrator.OwnedID(c, engine, was.Name, a.stack, "")
		if ierr != nil || was.Live == nil && id != "" || was.Live != nil && id != was.Live.ID {
			return err
		}
	}
	if rerr := a.restoreFiles(c); rerr != nil {
		return errors.Join(err, &core.RollbackError{Err: rerr})
	}
	return err
}
