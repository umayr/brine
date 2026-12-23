package dag

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// restoreTimeout bounds putting the previous containers back, or removing them
// after a good update. It is not the deployment's: that one may have run out.
const restoreTimeout = 2 * time.Minute

// Rollback makes Run keep each container it replaces, renamed and stopped,
// until the whole run is ready, and put them all back if it is not. It takes
// precedence over KeepOnCancel. The caller must refuse what cannot be put back:
// network owners and their consumers, jobs and removals.
func (g *Graph) Rollback(on bool) { g.rollback = on }

// BeforePutBack is called when a run with Rollback has failed, after the
// containers it created are removed and before a previous one is started
// again: what the caller changed for the new containers goes back here.
func (g *Graph) BeforePutBack(f func(context.Context) error) { g.undo = f }

// RolledBackError is a failed run after which every replaced container is back.
type RolledBackError struct {
	Services []string
	Err      error
}

func (e *RolledBackError) Error() string {
	return fmt.Sprintf("%v; rolled back: %s restored", e.Err, strings.Join(e.Services, ", "))
}
func (e *RolledBackError) Unwrap() error { return e.Err }

// RollbackError is a failed run whose previous containers could not all be put
// back.
type RollbackError struct{ Err error }

func (e *RollbackError) Error() string {
	return fmt.Sprintf("rollback incomplete; inspect the stack, then run dill recover: %v", e.Err)
}
func (e *RollbackError) Unwrap() error { return e.Err }

// replaced is a container a run is replacing.
type replaced struct {
	service, name, id string
	running           bool
}

// observeReplaced notes a container before it is stopped.
func observeReplaced(ctx context.Context, engine orchestrator.Engine, service, name, id string) (replaced, error) {
	status, err := engine.ServiceStatus(ctx, id)
	if err != nil {
		return replaced{}, fmt.Errorf("service %q: read state before replacement: %w", service, err)
	}
	if status == nil || status.State == "" {
		return replaced{}, fmt.Errorf("service %q: the engine gave no state before replacement", service)
	}
	// A paused container, or one between two restarts, is not one that ended.
	running := status.State == "running" || status.State == "restarting" || status.State == "paused"
	return replaced{service, name, id, running}, nil
}

// setAside renames a stopped container out of the way of its replacement.
func (r replaced) setAside(ctx context.Context, engine orchestrator.Engine) error {
	renamer, ok := engine.(orchestrator.RenameEngine)
	if !ok {
		return errors.New("this engine cannot rename containers, which rollback needs")
	}
	return renamer.RenameContainer(ctx, r.id, orchestrator.PreviousName(r.name, r.running))
}

// putBack restores the containers, in the order they were replaced. It goes by
// what the engine has now, so it also settles a stop, rename or create whose
// answer was lost.
func putBack(ctx context.Context, engine orchestrator.Engine, stack string, all []replaced) error {
	var errs []error
	for _, r := range all {
		if err := r.putBack(ctx, engine, stack); err != nil {
			errs = append(errs, fmt.Errorf("service %q: %w", r.service, err))
		}
	}
	return errors.Join(errs...)
}

func (r replaced) putBack(ctx context.Context, engine orchestrator.Engine, stack string) error {
	id, err := orchestrator.OwnedID(ctx, engine, r.name, stack, r.service)
	if err != nil {
		return err
	}
	if id != r.id {
		aside := orchestrator.PreviousName(r.name, r.running)
		// Never remove the replacement before the previous one is known to be
		// there to take its place.
		held, err := orchestrator.OwnedID(ctx, engine, aside, stack, r.service)
		if err != nil {
			return err
		}
		if held != r.id {
			return fmt.Errorf("the previous container is no longer at %s", aside)
		}
		if id != "" {
			if err := orchestrator.RemoveContainer(ctx, engine, r.name, id); err != nil {
				return err
			}
		}
		renamer, ok := engine.(orchestrator.RenameEngine)
		if !ok {
			return errors.New("this engine cannot rename containers")
		}
		if err := renamer.RenameContainer(ctx, r.id, r.name); err != nil {
			return fmt.Errorf("rename the previous container back: %w", err)
		}
	}
	if !r.running {
		return nil
	}
	if err := engine.StartExisting(ctx, r.id); err != nil {
		return fmt.Errorf("start the previous container: %w", err)
	}
	return waitReady(ctx, engine, r.id, false, r.service, func(string) {})
}

// settle ends a run that can be rolled back. runErr is why it failed, or nil.
func settle(ctx context.Context, engine orchestrator.Engine, stack string, all []replaced, runErr error, undo func(context.Context) error) error {
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreTimeout)
	defer cancel()
	if runErr != nil {
		if undo != nil {
			// A previous container must not start on what was made for the new one.
			if err := undo(c); err != nil {
				return errors.Join(runErr, &RollbackError{err})
			}
		}
		if len(all) == 0 {
			return runErr
		}
		if err := putBack(c, engine, stack, all); err != nil {
			return errors.Join(runErr, &RollbackError{err})
		}
		services := make([]string, 0, len(all))
		for _, r := range all {
			services = append(services, r.service)
		}
		slices.Sort(services)
		return &RolledBackError{Services: services, Err: runErr}
	}
	var errs []error
	for _, r := range all {
		if err := engine.RemoveService(c, r.id); err != nil {
			errs = append(errs, fmt.Errorf("the update is live, but the previous container %s was not removed; run dill recover --current: %w",
				orchestrator.PreviousName(r.name, r.running), err))
		}
	}
	return errors.Join(errs...)
}

// Previous is a container an interrupted update left set aside.
type Previous struct {
	Service string
	Name    string // the container's own name, without the suffix
	Running bool   // it was running when it was set aside
	ID      string
}

// FindPrevious lists the containers of a stack that updates set aside.
func FindPrevious(ctx context.Context, engine orchestrator.Engine, stack string) ([]Previous, error) {
	names, err := engine.ListStack(ctx, stack)
	if err != nil {
		return nil, fmt.Errorf("list stack: %w", err)
	}
	slices.Sort(names)
	var out []Previous
	for _, name := range names {
		original, running, ok := orchestrator.ParsePreviousName(name)
		if !ok {
			continue
		}
		live, err := engine.InspectConfig(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("inspect %s: %w", name, err)
		}
		service := ""
		if live != nil {
			service = live.SystemLabels["dill.service"]
		}
		if err := orchestrator.CheckOwnership(name, stack, service, live); err != nil {
			return nil, err
		}
		if live.ID == "" {
			return nil, fmt.Errorf("inspect %s: empty container ID", name)
		}
		out = append(out, Previous{Service: service, Name: original, Running: running, ID: live.ID})
	}
	return out, nil
}

// RecoverUpdate settles an interrupted update. With current, the containers now under
// the services' names stay and the previous ones are removed; otherwise the
// previous ones take their places again.
func RecoverUpdate(ctx context.Context, engine orchestrator.Engine, stack string, found []Previous, current bool) error {
	if !current {
		all := make([]replaced, 0, len(found))
		for _, p := range found {
			all = append(all, replaced{p.Service, p.Name, p.ID, p.Running})
		}
		return putBack(ctx, engine, stack, all)
	}
	// Check all of them first: without a replacement, the previous container is
	// the only one the service has.
	for _, p := range found {
		id, err := orchestrator.OwnedID(ctx, engine, p.Name, stack, p.Service)
		if err != nil {
			return err
		}
		if id == "" {
			return fmt.Errorf("service %q has no current container; nothing was removed", p.Service)
		}
	}
	var errs []error
	for _, p := range found {
		aside := orchestrator.PreviousName(p.Name, p.Running)
		if err := orchestrator.RemoveContainer(ctx, engine, aside, p.ID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
