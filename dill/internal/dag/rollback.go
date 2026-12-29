package dag

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// What the steps of ending a run with Rollback get at least. They are not on
// the deployment's context: that one may have run out.
const (
	teardownTimeout = time.Minute     // removing the new containers
	restoreTimeout  = 2 * time.Minute // putting the previous ones back, or removing them
)

// rollbackBound is how long a step may take: what the recipe says it can need,
// up to the deployment's own limit, and never less than floor.
func rollbackBound(floor, need, limit time.Duration) time.Duration {
	return max(floor, min(need, limit))
}

// HealthWait is how long a service's own health check may take to decide, with
// the engines' defaults where the recipe says nothing.
func HealthWait(svc *config.Service) time.Duration {
	if !svc.HasHealthCheck() {
		return 0
	}
	hc := svc.HealthCheck
	or := func(raw *json.RawMessage, otherwise time.Duration) time.Duration {
		if d, err := config.ParsePklDuration(raw); err == nil && d > 0 {
			return d
		}
		return otherwise
	}
	retries := 3
	if hc.Retries != nil && *hc.Retries > 0 {
		retries = *hc.Retries
	}
	return or(hc.StartPeriod, 0) + time.Duration(retries)*(or(hc.Interval, 30*time.Second)+or(hc.Timeout, 30*time.Second))
}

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
type RollbackError struct {
	// Restored and Missing are the services whose previous containers are
	// back, and those where that is not confirmed.
	Restored, Missing []string
	Err               error
}

func (e *RollbackError) Error() string {
	msg := "rollback incomplete; inspect the stack, then run dill recover"
	if len(e.Restored) > 0 {
		msg += "; back: " + strings.Join(e.Restored, ", ")
	}
	if len(e.Missing) > 0 {
		msg += "; not confirmed back: " + strings.Join(e.Missing, ", ")
	}
	return fmt.Sprintf("%s: %v", msg, e.Err)
}
func (e *RollbackError) Unwrap() error { return e.Err }

// replaced is a container a run is replacing.
type replaced struct {
	service, name, id string
	running           bool
	// taken is set for a container Dill did not make that gives way to the
	// service's. It is kept, and its own restart policy goes back with it.
	taken *Taken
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
	return replaced{service: service, name: name, id: id, running: running}, nil
}

// setAside renames a stopped container out of the way of its replacement.
func (r replaced) setAside(ctx context.Context, engine orchestrator.Engine) error {
	return engine.RenameContainer(ctx, r.id, orchestrator.PreviousName(r.name, r.running))
}

// putBack restores the containers, in the order they were replaced. It goes by
// what the engine has now, so it also settles a stop, rename or create whose
// answer was lost. It reports the services that are back and those that are
// not, both sorted.
//
// made are the containers a take-over created. All are removed first, and if
// one cannot be, nothing is started. No taken over container starts either
// while another previous one could not be put back: old and new never run at
// once on the same data.
func putBack(ctx context.Context, engine orchestrator.Engine, stack string, all []replaced, made []Made) (back, missing []string, _ error) {
	if err := removeMade(ctx, engine, stack, made); err != nil {
		for _, r := range all {
			missing = append(missing, r.service)
		}
		slices.Sort(missing)
		return nil, missing, fmt.Errorf("no old container was started, as a new one is still there: %w", err)
	}
	var errs []error
	// Set where one that was not taken over did not go back.
	var replacedFailed bool
	ordered := slices.Clone(all)
	slices.SortStableFunc(ordered, func(a, b replaced) int { return cmp.Compare(rank(a), rank(b)) })
	for _, r := range ordered {
		// Each taken over one that can start does: they are the old app.
		if r.taken != nil && replacedFailed {
			missing = append(missing, r.service)
			errs = append(errs, fmt.Errorf("service %q: %s is not started, as not everything else went back", r.service, r.name))
			continue
		}
		if err := r.putBack(ctx, engine, stack); err != nil {
			missing = append(missing, r.service)
			errs = append(errs, fmt.Errorf("service %q: %w", r.service, err))
			replacedFailed = replacedFailed || r.taken == nil
		} else {
			back = append(back, r.service)
		}
	}
	slices.Sort(back)
	slices.Sort(missing)
	return back, missing, errors.Join(errs...)
}

// rank puts the containers Dill did not make last.
func rank(r replaced) int {
	if r.taken != nil {
		return 1
	}
	return 0
}

func (r replaced) putBack(ctx context.Context, engine orchestrator.Engine, stack string) error {
	if r.taken != nil {
		return r.giveBack(ctx, engine)
	}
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
		if err := engine.RenameContainer(ctx, r.id, r.name); err != nil {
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
func settle(ctx context.Context, engine orchestrator.Engine, stack string, all []replaced, made []Made, bound time.Duration, runErr error, undo func(context.Context) error) error {
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), bound)
	defer cancel()
	if runErr != nil {
		if undo != nil {
			// A previous container must not start on what was made for the new one.
			if err := undo(c); err != nil {
				missing := make([]string, 0, len(all))
				for _, r := range all {
					missing = append(missing, r.service)
				}
				slices.Sort(missing)
				return errors.Join(runErr, &RollbackError{Missing: missing, Err: err})
			}
		}
		if len(all) == 0 {
			return runErr
		}
		back, missing, err := putBack(c, engine, stack, all, made)
		if err != nil {
			if c.Err() != nil {
				err = fmt.Errorf("the rollback ran out of its %s: %w", bound, err)
			}
			return errors.Join(runErr, &RollbackError{Restored: back, Missing: missing, Err: err})
		}
		return &RolledBackError{Services: back, Err: runErr}
	}
	var errs []error
	for _, r := range all {
		if r.taken != nil {
			continue // kept until someone removes it
		}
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
	// Taken is set for a container that was taken over.
	Taken *Taken
	// Made says that this is instead a container a take-over created, which
	// goes before any previous one is put back. It has no ID.
	Made bool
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

// SplitGone takes out of found the taken over containers that someone removed:
// there is nothing to put back or keep, and they block nothing.
func SplitGone(ctx context.Context, engine orchestrator.Engine, found []Previous) (left, gone []Previous, _ error) {
	for _, p := range found {
		if p.Taken != nil {
			_, err := engine.InspectConfig(ctx, p.ID)
			if errors.Is(err, orchestrator.ErrNotFound) {
				gone = append(gone, p)
				continue
			}
			if err != nil {
				return nil, nil, fmt.Errorf("inspect %s: %w", p.Name, err)
			}
		}
		left = append(left, p)
	}
	return left, gone, nil
}

// RecoverUpdate settles an interrupted update. With current, the containers now under
// the services' names stay and the previous ones are removed; otherwise the
// previous ones take their places again.
func RecoverUpdate(ctx context.Context, engine orchestrator.Engine, stack string, found []Previous, current bool) error {
	if !current {
		var all []replaced
		var made []Made
		for _, p := range found {
			if p.Made {
				made = append(made, Made{Service: p.Service, Name: p.Name})
				continue
			}
			all = append(all, replaced{p.Service, p.Name, p.ID, p.Running, p.Taken})
		}
		_, _, err := putBack(ctx, engine, stack, all, made)
		return err
	}
	// Check all of them first: without a replacement, the previous container is
	// the only one the service has.
	for _, p := range found {
		if p.Made {
			continue
		}
		name := p.Name
		if p.Taken != nil {
			name = p.Taken.New
		}
		id, err := orchestrator.OwnedID(ctx, engine, name, stack, p.Service)
		if err != nil {
			return err
		}
		if id == "" {
			return fmt.Errorf("service %q has no current container; nothing was removed", p.Service)
		}
	}
	var errs []error
	for _, p := range found {
		if p.Taken != nil || p.Made {
			continue // both stay, as after any take-over
		}
		aside := orchestrator.PreviousName(p.Name, p.Running)
		if err := orchestrator.RemoveContainer(ctx, engine, aside, p.ID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
