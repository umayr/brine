package takeover

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Record is what take-overs of one stack on one engine have done. It is written
// before the first change, so that one that was killed is known.
type Record struct {
	Version   int    `json:"version"`
	Engine    string `json:"engine"`
	Stack     string `json:"stack"`
	RequestID string `json:"request,omitempty"`
	// Moving are the containers of a take-over that is running or was
	// interrupted, and Kept those a finished one left stopped, in the order
	// they had started.
	Moving []dag.Taken `json:"moving,omitempty"`
	Kept   []dag.Taken `json:"kept,omitempty"`
	// Made are the containers that take-over creates.
	Made []dag.Made `json:"made,omitempty"`
}

// ErrUnreadable is a record that cannot be read. It is never taken as there
// being none.
var ErrUnreadable = errors.New("the record of containers taken over cannot be read")

func recordPath(dir, engine, stack string) string {
	sum := sha256.Sum256([]byte(engine + "\x00" + stack))
	return filepath.Join(dir, "takeover", hex.EncodeToString(sum[:16])+".json")
}

// Read gives an empty record when there is none.
func Read(dir, engine, stack string) (Record, error) {
	empty := Record{Version: 1, Engine: engine, Stack: stack}
	data, err := os.ReadFile(recordPath(dir, engine, stack))
	if errors.Is(err, fs.ErrNotExist) {
		return empty, nil
	}
	var rec Record
	if err != nil || json.Unmarshal(data, &rec) != nil || rec.Version != 1 || rec.Engine != engine || rec.Stack != stack {
		return empty, ErrUnreadable
	}
	return rec, nil
}

// Write replaces the record, or removes it when it says nothing.
func Write(dir string, rec Record) (err error) {
	name := recordPath(dir, rec.Engine, rec.Stack)
	defer func() {
		if err != nil {
			err = fmt.Errorf("the record of containers taken over cannot be written: %w", err)
		}
	}()
	if len(rec.Moving)+len(rec.Kept) == 0 {
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	folder := filepath.Dir(name)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(folder, ".record-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = coordination.Sync(f)
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), name); err != nil {
		return err
	}
	// The folder too: the record must be there after a power cut.
	d, err := os.Open(folder)
	if err != nil {
		return err
	}
	return errors.Join(coordination.Sync(d), d.Close())
}

// Interrupted is what a stack with a take-over that did not end is refused
// with.
var Interrupted = fmt.Errorf("%w: a take-over of running containers is running or was interrupted", orchestrator.ErrInterruptedUpdate)

// named reports whether the container with this ID has the name.
func named(ctx context.Context, engine orchestrator.Engine, name, id string) (bool, error) {
	live, err := engine.InspectConfig(ctx, name)
	if errors.Is(err, orchestrator.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return live.ID == id, nil
}

// Settle records what became of the containers that were being taken over.
// succeeded says that the new ones are all there, so those that are still set
// aside are kept. Containers that are back under their names are forgotten. One
// that is neither leaves the record as it was, for a recover.
func Settle(ctx context.Context, engine orchestrator.Engine, dir, engineID, stack string, succeeded bool) error {
	rec, err := Read(dir, engineID, stack)
	if err != nil || len(rec.Moving) == 0 {
		return err
	}
	var kept []dag.Taken
	for _, t := range rec.Moving {
		back, err := named(ctx, engine, t.Name, t.ID)
		if err != nil {
			return err
		}
		if back {
			continue
		}
		aside, err := named(ctx, engine, orchestrator.TakenName(t.Name), t.ID)
		if err != nil {
			return err
		}
		if !aside {
			// Removed by hand: there is nothing left to keep or put back.
			if _, err := engine.InspectConfig(ctx, t.ID); errors.Is(err, orchestrator.ErrNotFound) {
				continue
			} else if err != nil {
				return err
			}
		}
		if !succeeded {
			return nil
		}
		kept = append(kept, t)
	}
	rec.Moving, rec.Made, rec.Kept = nil, nil, append(rec.Kept, kept...)
	return Write(dir, rec)
}

// Begin records the containers a take-over is about to change and those it is
// about to create.
func Begin(dir, engineID, stack, requestID string, taken []dag.Taken, made []dag.Made) error {
	rec, err := Read(dir, engineID, stack)
	if err != nil {
		return err
	}
	if len(rec.Moving) > 0 {
		return Interrupted
	}
	// What was kept and is taken over again was put back by hand.
	rec.Kept = slices.DeleteFunc(rec.Kept, func(k dag.Taken) bool {
		return slices.ContainsFunc(taken, func(t dag.Taken) bool { return t.ID == k.ID })
	})
	rec.RequestID, rec.Moving, rec.Made = requestID, taken, made
	return Write(dir, rec)
}

// Previous are the containers of an interrupted take-over, as a recover acts on
// them: those it was taking over and those it was to create.
func (r Record) Previous() []dag.Previous {
	var out []dag.Previous
	for _, t := range r.Moving {
		out = append(out, dag.Previous{Service: t.Service, Name: t.Name, Running: t.Running, ID: t.ID, Taken: &t})
	}
	for _, m := range r.Made {
		out = append(out, dag.Previous{Service: m.Service, Name: m.Name, Made: true})
	}
	return out
}

// Forget takes the kept containers off the record. They stay as they are. The
// caller holds the stack's lock.
func Forget(dir, engineID, stack string) error {
	rec, err := Read(dir, engineID, stack)
	if err != nil || len(rec.Kept) == 0 {
		return err
	}
	rec.Kept = nil
	return Write(dir, rec)
}

// Kept is a container a take-over left stopped.
type Kept struct {
	dag.Taken
	Running bool // someone started it again
}

// ListKept are the kept containers that are still there under their kept names.
func ListKept(ctx context.Context, engine orchestrator.Engine, dir, engineID, stack string) ([]Kept, error) {
	rec, err := Read(dir, engineID, stack)
	if err != nil {
		return nil, err
	}
	var out []Kept
	for _, t := range rec.Kept {
		aside, err := named(ctx, engine, orchestrator.TakenName(t.Name), t.ID)
		if err != nil {
			return nil, err
		}
		if !aside {
			continue
		}
		status, err := engine.ServiceStatus(ctx, t.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, Kept{Taken: t, Running: status.State == "running" || status.State == "restarting" || status.State == "paused"})
	}
	return out, nil
}

// RemoveKept removes the kept containers with these IDs, and nothing else: no
// volume, network or image. One that runs stays. It returns the names of those
// it removed. The caller holds the stack's lock.
func RemoveKept(ctx context.Context, engine orchestrator.Engine, dir, engineID, stack string, ids []string) ([]string, error) {
	kept, err := ListKept(ctx, engine, dir, engineID, stack)
	if err != nil {
		return nil, err
	}
	rec, err := Read(dir, engineID, stack)
	if err != nil {
		return nil, err
	}
	var removed []string
	var errs []error
	left := []dag.Taken{}
	for _, k := range kept {
		if !slices.Contains(ids, k.ID) {
			left = append(left, k.Taken)
			continue
		}
		if k.Running {
			left = append(left, k.Taken)
			errs = append(errs, fmt.Errorf("%s runs, so it stays", orchestrator.TakenName(k.Name)))
			continue
		}
		if err := engine.RemoveService(ctx, k.ID); err != nil {
			left = append(left, k.Taken)
			errs = append(errs, fmt.Errorf("remove %s: %w", orchestrator.TakenName(k.Name), err))
			continue
		}
		removed = append(removed, k.Name)
	}
	rec.Kept = left
	return removed, errors.Join(append(errs, Write(dir, rec))...)
}
