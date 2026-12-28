package dag

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Taken is a container Dill did not make that gives way to a service's: it is
// stopped and renamed, never removed, and goes back if the run fails. The JSON
// form is the record a host keeps of it.
type Taken struct {
	ID      string `json:"id"`
	Name    string `json:"name"` // before it was taken over
	Service string `json:"service"`
	// New is the name of the service's container.
	New     string `json:"new"`
	Project string `json:"project,omitempty"` // its Compose project
	Running bool   `json:"running"`
	// Restart and Retries are the restart policy it had.
	Restart string        `json:"restart,omitempty"`
	Retries int           `json:"retries,omitempty"`
	Stop    time.Duration `json:"stop"` // its own stop grace period
}

// Made is a container a take-over creates, by the name it will have.
type Made struct {
	Service string `json:"service"`
	Name    string `json:"name"`
}

// takeOverSettle is how long the new containers of a take-over have to stay up.
const takeOverSettle = 5 * time.Second

// stayedUp checks, a short while after every service is ready, that none of the
// new containers has ended or been restarted. A service without a health check
// is ready as soon as it runs, which is not enough to leave the old app stopped.
func (r *run) stayedUp(ctx context.Context) error {
	select {
	case <-time.After(takeOverSettle):
	case <-ctx.Done():
		// Time that ran out is a wait that ran out, not an engine that is away.
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("%w: the time ran out before the new containers had stayed up for %s", orchestrator.ErrConditionFailed, takeOverSettle)
		}
		return fmt.Errorf("deployment canceled after readiness: %w", ctx.Err())
	}
	containers, err := r.Engine.ListHostContainers(ctx)
	if err != nil {
		return fmt.Errorf("check that the new containers stayed up: %w", err)
	}
	for i, id := range r.started {
		n := r.index[r.created[i]]
		if n.waitCompletion {
			continue // it was to end
		}
		at := slices.IndexFunc(containers, func(c orchestrator.HostContainer) bool { return c.ID == id })
		if at < 0 || !containers[at].Running || containers[at].Restarts > 0 {
			return fmt.Errorf("%w: service %q did not stay up", orchestrator.ErrConditionFailed, n.name)
		}
	}
	return nil
}

// takeOver stops and sets aside the containers of [Options.TakeOver], in the
// reverse of the order they started in. Each is checked to be the one reviewed.
// What was begun when it fails is for the caller to put back.
func (r *run) takeOver(ctx context.Context) error {
	// All of them first, so that a reboot in the middle starts none that was
	// already stopped.
	for _, t := range r.TakeOver {
		live, err := r.Engine.InspectConfig(ctx, t.Name)
		if errors.Is(err, orchestrator.ErrNotFound) || err == nil && live.ID != t.ID {
			return fmt.Errorf("the container %s is not the one that was reviewed", t.Name)
		}
		if err != nil {
			return fmt.Errorf("inspect %s: %w", t.Name, err)
		}
		r.mu.Lock()
		r.previous = append(r.previous, replaced{service: t.Service, name: t.Name, id: t.ID, running: t.Running, taken: &t})
		r.mu.Unlock()
		if err := r.Engine.SetRestartPolicy(ctx, t.ID, "no", 0); err != nil {
			return fmt.Errorf("switch off the restart policy of %s: %w", t.Name, err)
		}
	}
	for _, t := range slices.Backward(r.TakeOver) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if r.Progress != nil {
			r.Progress(t.Service, "taking over "+t.Name)
		}
		if err := r.Engine.RenameContainer(ctx, t.ID, orchestrator.TakenName(t.Name)); err != nil {
			return fmt.Errorf("rename %s: %w", t.Name, err)
		}
		limit := t.Stop // it was checked to fit in the deployment's time
		// Seen through, so that the engine is not still stopping the container
		// when it is put back.
		through, done := Outlast(ctx, limit)
		err := r.Engine.StopWithin(through, t.ID, limit)
		done()
		if err != nil {
			return fmt.Errorf("stop %s: %w", t.Name, err)
		}
	}
	return ctx.Err()
}

// removeMade removes the containers a take-over created, those that depend on
// others first. What else has one of their names is left alone.
func removeMade(ctx context.Context, engine orchestrator.Engine, stack string, made []Made) error {
	var errs []error
	for _, m := range slices.Backward(made) {
		live, err := engine.InspectConfig(ctx, m.Name)
		if errors.Is(err, orchestrator.ErrNotFound) {
			continue
		}
		if err == nil {
			// The container that was taken over can have the same name.
			if orchestrator.CheckOwnership(m.Name, stack, m.Service, live) != nil {
				continue
			}
			err = orchestrator.RemoveContainer(ctx, engine, m.Name, live.ID)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("remove the new container %s: %w", m.Name, err))
		}
	}
	return errors.Join(errs...)
}

// giveBack returns a taken over container to what it was. It goes by what the
// engine has now, so it settles a take-over that ended at any step.
func (r replaced) giveBack(ctx context.Context, engine orchestrator.Engine) error {
	if _, err := engine.InspectConfig(ctx, r.id); err != nil {
		return fmt.Errorf("the container %s cannot be read, as %s: %w", r.name, orchestrator.TakenName(r.name), err)
	}
	holder, err := engine.InspectConfig(ctx, r.name)
	switch {
	case errors.Is(err, orchestrator.ErrNotFound):
		if err := engine.RenameContainer(ctx, r.id, r.name); err != nil {
			return fmt.Errorf("rename %s back: %w", orchestrator.TakenName(r.name), err)
		}
	case err != nil:
		return err
	case holder.ID != r.id:
		return fmt.Errorf("another container is named %s; the old one is %s", r.name, orchestrator.TakenName(r.name))
	}
	if err := engine.SetRestartPolicy(ctx, r.id, r.taken.Restart, r.taken.Retries); err != nil {
		return fmt.Errorf("%s is back, but its restart policy %q is not set: %w", r.name, r.taken.Restart, err)
	}
	if !r.running {
		return nil
	}
	if err := engine.StartExisting(ctx, r.id); err != nil {
		return fmt.Errorf("start %s: %w", r.name, err)
	}
	return waitReady(ctx, engine, r.id, false, r.service, func(string) {})
}
