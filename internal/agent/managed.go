package agent

import (
	"context"
	"errors"

	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
)

// ManagedRefusal is a bounded, operator-safe reason a Dill-managed container
// cannot be operated on. Nothing was mutated when it is returned.
type ManagedRefusal struct{ Message string }

func (e *ManagedRefusal) Error() string { return e.Message }

// ErrInspectUnavailable means ownership could not be determined; nothing ran.
var ErrInspectUnavailable = errors.New("container inspection unavailable")

func refuse(msg string) error { return &ManagedRefusal{Message: msg} }

// ManagedService identifies the one Dill service backing a managed container.
type ManagedService struct {
	Stack, Service, PklPath string
}

// ResolveManagedService returns (nil, nil) for a container with no Dill
// association. For an associated container it returns the owning local stack and
// service, or a *ManagedRefusal. Any inconsistency fails closed; callers must
// never fall back to a direct engine mutation.
func ResolveManagedService(ctx context.Context, ag Agent, st store.StackStore, id string) (*ManagedService, error) {
	c, err := ag.Engine().InspectContainer(ctx, id)
	if err != nil || c == nil || c.ID == "" {
		return nil, ErrInspectUnavailable
	}
	if !engine.DillAssociated(c) {
		return nil, nil
	}
	if engine.SetAside(*c) {
		return nil, refuse("An update set this container aside. Recover the stack from its page; no action was taken")
	}
	if _, secret := c.Labels["dill.secret-enabled"]; secret {
		return nil, refuse(engine.ErrCheckedUpRequired.Error())
	}
	stackName, service := c.Labels["dill.stack"], c.Labels["dill.service"]
	if c.Labels["dill.managed"] != "true" || stackName == "" || c.Stack != stackName || !dill.ValidService(service) {
		return nil, refuse("Container's Dill labels are incomplete or inconsistent; use the stack page")
	}
	runner := ag.Dill()
	if st == nil || runner == nil || runner.ResolveStack == nil {
		return nil, refuse("Stack ownership unavailable; no action was taken")
	}
	stack, err := st.Get(stackName)
	if err != nil || stack == nil || stack.Name != stackName {
		return nil, refuse("Owning stack is not registered in Brine; no action was taken")
	}
	if stack.RemoteGit != nil {
		return nil, refuse("Owning stack does not execute on the local target; no action was taken")
	}
	if resolved, err := runner.ResolveStack(stack.PklPath); err != nil || resolved != stackName {
		return nil, refuse("Owning stack identity could not be confirmed; no action was taken")
	}
	return &ManagedService{Stack: stackName, Service: service, PklPath: stack.PklPath}, nil
}
