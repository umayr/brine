package orchestrator

import (
	"context"
	"errors"
	"fmt"

	"github.com/umayr/brine/dill/internal/config"
)

// RemovalEngine is the capability required for checked container removal.
type RemovalEngine interface {
	InspectConfig(context.Context, string) (*LiveConfig, error)
	StopService(context.Context, string) error
	RemoveService(context.Context, string) error
}

// RemovalTarget identifies requested containers, not arbitrary engine objects.
// Service may be empty for label-discovered cleanup; capture pins the live label.
type RemovalTarget struct{ Name, Service string }
type OwnedResource struct{ Name, Service, ID string }

// RemovalIntent is an in-process snapshot of owned container identities. It is
// not a persisted authorization token, rollback plan, or permission to delete
// volumes/images/networks. Capture it before requesting destructive confirmation.
type RemovalIntent struct {
	Stack     string
	Resources []OwnedResource
	// Lives are the containers as they were read, by ID.
	Lives map[string]*LiveConfig
}

// Shares says whether consumer used owner's network when it was read.
func (i *RemovalIntent) Shares(consumer, owner OwnedResource) bool {
	live := i.Lives[consumer.ID]
	if live == nil {
		return false
	}
	ref := sharedNetwork(live.NetworkMode)
	return ref != "" && (ref == owner.ID || ref == owner.Name)
}

// DownHooks is the digest of the down hooks a container was applied with.
func (i *RemovalIntent) DownHooks(id string) string {
	return i.Lives[id].SystemLabels[config.DownHookLabel]
}

func CaptureRemovalIntent(ctx context.Context, engine RemovalEngine, stack string, targets []RemovalTarget) (*RemovalIntent, error) {
	intent := &RemovalIntent{Stack: stack, Lives: map[string]*LiveConfig{}}
	seen := map[string]bool{}
	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if seen[target.Name] {
			continue
		}
		seen[target.Name] = true
		live, err := engine.InspectConfig(ctx, target.Name)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, &ResourceError{"inspect removal intent", target.Name, "", err}
		}
		service := target.Service
		if live != nil && service == "" {
			service = live.SystemLabels["dill.service"]
		}
		if err := CheckOwnership(target.Name, stack, service, live); err != nil {
			return nil, err
		}
		if live.ID == "" {
			return nil, &ResourceError{"capture removal intent", target.Name, "", errors.New("empty container ID")}
		}
		intent.Lives[live.ID] = live
		intent.Resources = append(intent.Resources, OwnedResource{target.Name, service, live.ID})
	}
	// Callers remove in this order unless a recipe's edges say otherwise.
	consumersFirst(intent.Resources, intent.Lives)
	return intent, ctx.Err()
}

// Revalidate refuses same-name replacements, including replacements labelled as
// owned by the same stack. Subsequent mutations must use the captured ID only.
func (i *RemovalIntent) Revalidate(ctx context.Context, engine RemovalEngine, resource OwnedResource) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	id, err := OwnedID(ctx, engine, resource.Name, i.Stack, resource.Service)
	if err != nil {
		return false, err
	}
	if id == "" {
		return false, nil
	}
	if id != resource.ID {
		return false, fmt.Errorf("%w: removal target %q changed since intent capture; retained", ErrOwnershipConflict, resource.Name)
	}
	return true, nil
}

// ErrRunning is why rm leaves a container.
var ErrRunning = errors.New("running, so rm leaves it")

// LeavingContainer is a container that is stopped or removed as it was reviewed.
type LeavingContainer struct {
	Name, Service, ID string
	// Check says whether it is still there. It fails if another container has
	// its name, and with ErrRunning if rm is to leave it.
	Check func(context.Context) (bool, error)
	// Stop and Remove are nil where that is not asked.
	Stop, Remove func(context.Context) error
	// Halted, where containers are taken side by side, says that what a step on
	// another did is not known, so none is made on this one any more.
	Halted func() bool
}

// ErrHalted is why a container is left while another was taken at once with it.
var ErrHalted = errors.New("left, as what was done to another container is not known")

// Leaving is how a container of the intent is stopped and removed.
func (i *RemovalIntent) Leaving(engine RemovalEngine, resource OwnedResource, stop, remove bool) LeavingContainer {
	out := LeavingContainer{Name: resource.Name, Service: resource.Service, ID: resource.ID,
		Check: func(ctx context.Context) (bool, error) { return i.Revalidate(ctx, engine, resource) }}
	if stop {
		out.Stop = func(ctx context.Context) error { return engine.StopService(ctx, resource.ID) }
	}
	if remove {
		out.Remove = func(ctx context.Context) error { return engine.RemoveService(ctx, resource.ID) }
	}
	return out
}

// Take checks the container before each step. One that did not stop is left.
func (c LeavingContainer) Take(ctx context.Context) error {
	for _, step := range []struct {
		name string
		do   func(context.Context) error
	}{{"stop", c.Stop}, {"remove (resource may be retained)", c.Remove}} {
		if step.do == nil {
			continue
		}
		if ok, err := c.Check(ctx); err != nil || !ok {
			return err
		}
		if c.Halted != nil && c.Halted() {
			return &ResourceError{step.name, c.Name, c.ID, ErrHalted}
		}
		if err := step.do(ctx); err != nil && !errors.Is(err, ErrNotFound) {
			return &ResourceError{step.name, c.Name, c.ID, err}
		}
	}
	return nil
}

// Remove revalidates before each mutation. Stop failures do not suppress an
// independent removal attempt; partial cleanup remains visible to the caller.
func (i *RemovalIntent) Remove(ctx context.Context, engine RemovalEngine, resource OwnedResource) error {
	ok, err := i.Revalidate(ctx, engine, resource)
	if err != nil || !ok {
		return err
	}
	var errs []error
	if err := engine.StopService(ctx, resource.ID); err != nil && !errors.Is(err, ErrNotFound) {
		errs = append(errs, &ResourceError{"stop", resource.Name, resource.ID, err})
	}
	ok, err = i.Revalidate(ctx, engine, resource)
	if err != nil {
		errs = append(errs, err)
	}
	if ok && err == nil {
		if err := engine.RemoveService(ctx, resource.ID); err != nil && !errors.Is(err, ErrNotFound) {
			errs = append(errs, &ResourceError{"remove (resource may be retained)", resource.Name, resource.ID, err})
		}
	}
	return errors.Join(errs...)
}
