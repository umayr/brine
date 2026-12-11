package engine

import (
	"context"
	"errors"
)

var ErrCheckedUpRequired = errors.New("container cannot be started or restarted directly; use checked stack up")

// LifecycleGuard blocks direct start/restart for Dill-associated containers (those run through Dill, see agent.ResolveManagedService) and
// consults the trusted deployment record even if its container label vanished.
// A nil record lookup means no Brine secret state has been configured.
type LifecycleGuard struct {
	Engine
	SecretEnabled func(string) (bool, error)
	LockStack     func(context.Context, string) (func(), error)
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

func (g *LifecycleGuard) inspectStart(ctx context.Context, id, expectedStack string, restart bool) (string, error) {
	c, err := g.Engine.InspectContainer(ctx, id)
	if err != nil || c == nil || c.ID == "" {
		return "", ErrCheckedUpRequired
	}
	if restart && DillAssociated(c) {
		return "", ErrCheckedUpRequired
	}
	labels := c.Labels
	if _, exists := labels["dill.secret-enabled"]; exists {
		return "", ErrCheckedUpRequired
	}
	managed, hasManaged := labels["dill.managed"]
	stack, hasStack := labels["dill.stack"]
	if stack != expectedStack {
		return "", ErrCheckedUpRequired
	}
	service, hasService := labels["dill.service"]
	if hasManaged || hasStack || hasService || c.Stack != "" {
		if managed != "true" || stack == "" || service == "" || c.Stack != stack {
			return "", ErrCheckedUpRequired
		}
		if g.SecretEnabled != nil {
			enabled, e := g.SecretEnabled(stack)
			if e != nil || enabled {
				return "", ErrCheckedUpRequired
			}
		}
	}
	if !restart && DillAssociated(c) {
		return "", ErrCheckedUpRequired
	}
	return c.ID, nil
}
func (g *LifecycleGuard) change(ctx context.Context, id string, restart bool) error {
	first, err := g.Engine.InspectContainer(ctx, id)
	if err != nil || first == nil || first.ID == "" {
		return ErrCheckedUpRequired
	}
	if restart && DillAssociated(first) {
		if _, secret := first.Labels["dill.secret-enabled"]; secret {
			return ErrCheckedUpRequired
		}
		return ErrCheckedUpRequired
	}
	stack := first.Labels["dill.stack"]
	if stack != "" && g.LockStack != nil {
		unlock, err := g.LockStack(ctx, stack)
		if err != nil {
			return err
		}
		defer unlock()
	}
	immutable, err := g.inspectStart(ctx, first.ID, stack, restart)
	if err != nil {
		return err
	}
	if immutable != first.ID {
		return ErrCheckedUpRequired
	}
	if restart {
		return g.Engine.RestartContainer(ctx, immutable)
	}
	if DillAssociated(first) {
		return ErrCheckedUpRequired
	}
	return g.Engine.StartContainer(ctx, immutable)
}
func (g *LifecycleGuard) StartContainer(ctx context.Context, id string) error {
	return g.change(ctx, id, false)
}
func (g *LifecycleGuard) RestartContainer(ctx context.Context, id string) error {
	return g.change(ctx, id, true)
}
