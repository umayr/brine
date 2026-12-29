package engine

import (
	"context"
	"errors"
	"fmt"
)

var ErrCheckedUpRequired = errors.New("container cannot be started or restarted directly; use checked stack up")

// ErrOwnContainer refuses what would take Brine away with nothing left to start
// it again.
var ErrOwnContainer = errors.New("This is the host's Brine; it can't stop or restart itself")

// LifecycleGuard blocks direct start/restart for Dill-associated containers
// (those run through Dill, see agent.ResolveManagedService), and stop/restart of
// the container Brine runs in.
type LifecycleGuard struct {
	Engine
	// Self is the ID of the container Brine runs in, or "".
	Self string
}

// RefuseOwn is nil only when id, whether a full or short ID or a name, is known
// not to be Brine's own container. A change that does not go through e's own
// StopContainer or RestartContainer, as a Dill run does not, asks this first.
func RefuseOwn(ctx context.Context, e Engine, id string) error {
	if g, ok := e.(*LifecycleGuard); ok {
		_, err := g.other(ctx, id)
		return err
	}
	return nil
}

// other is id resolved to a container that is not Brine's own. Outside a
// container there is none to resolve, and id is returned as it is.
func (g *LifecycleGuard) other(ctx context.Context, id string) (string, error) {
	if g.Self == "" {
		return id, nil
	}
	c, err := g.Engine.InspectContainer(ctx, id)
	if err != nil {
		return "", fmt.Errorf("inspect container: %w", err)
	}
	if c == nil || c.ID == "" {
		return "", errors.New("inspect container: no ID")
	}
	if c.ID == g.Self {
		return "", ErrOwnContainer
	}
	return c.ID, nil
}

func (g *LifecycleGuard) ListContainers(ctx context.Context) ([]ContainerInfo, error) {
	list, err := g.Engine.ListContainers(ctx)
	for i := range list {
		list[i].Self = g.Self != "" && list[i].ID == g.Self
	}
	return list, err
}

func (g *LifecycleGuard) InspectContainer(ctx context.Context, id string) (*ContainerInfo, error) {
	c, err := g.Engine.InspectContainer(ctx, id)
	if c != nil {
		c.Self = g.Self != "" && c.ID == g.Self
	}
	return c, err
}

func (g *LifecycleGuard) StopContainer(ctx context.Context, id string) error {
	id, err := g.other(ctx, id)
	if err != nil {
		return err
	}
	return g.Engine.StopContainer(ctx, id)
}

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
	id, err := g.other(ctx, id)
	if err != nil {
		return err
	}
	id, err = g.free(ctx, id)
	if err != nil {
		return err
	}
	return g.Engine.RestartContainer(ctx, id)
}
