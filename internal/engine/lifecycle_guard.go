package engine

import (
	"context"
	"errors"
)

var ErrCheckedUpRequired = errors.New("container cannot be started or restarted directly; use checked stack up")

// LifecycleGuard blocks direct start/restart for Dill-associated containers
// (those run through Dill, see agent.ResolveManagedService).
type LifecycleGuard struct{ Engine }

// DillAssociated reports whether labels or stack association tie c to Dill.
func DillAssociated(c *ContainerInfo) bool {
	for _, key := range []string{"dill.managed", "dill.stack", "dill.service", "dill.secret-enabled"} {
		if _, exists := c.Labels[key]; exists {
			return true
		}
	}
	return c.Stack != ""
}

// free is the ID of a container that is not Dill's. The change is made on that
// ID, whose labels cannot change, and not on a name another may take.
func (g *LifecycleGuard) free(ctx context.Context, id string) (string, error) {
	c, err := g.Engine.InspectContainer(ctx, id)
	if err != nil || c == nil || c.ID == "" || DillAssociated(c) {
		return "", ErrCheckedUpRequired
	}
	return c.ID, nil
}

func (g *LifecycleGuard) StartContainer(ctx context.Context, id string) error {
	id, err := g.free(ctx, id)
	if err != nil {
		return err
	}
	return g.Engine.StartContainer(ctx, id)
}

func (g *LifecycleGuard) RestartContainer(ctx context.Context, id string) error {
	id, err := g.free(ctx, id)
	if err != nil {
		return err
	}
	return g.Engine.RestartContainer(ctx, id)
}
