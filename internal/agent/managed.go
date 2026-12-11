package agent

import (
	"context"
	"errors"
	"io"
	"time"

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

// Run executes action (start, stop or restart) for exactly this service through
// the Dill runner, under the same per-stack admission lock as stack actions.
func (m *ManagedService) Run(ctx context.Context, ag Agent, action string) error {
	runner := ag.Dill()
	if runner == nil {
		return refuse("Dill is unavailable; no action was taken")
	}
	admit, cancel := context.WithTimeout(ctx, 30*time.Second)
	unlock, err := runner.LockStackContext(admit, m.Stack)
	cancel()
	if err != nil {
		return refuse("Stack is busy or blocked; no action was taken")
	}
	defer unlock()
	switch action {
	case "start":
		err = runner.Start(ctx, m.PklPath, io.Discard, m.Service)
	case "stop":
		err = runner.Stop(ctx, m.PklPath, io.Discard, m.Service)
	case "restart":
		err = runner.Restart(ctx, m.PklPath, io.Discard, m.Service)
	default:
		return refuse("Unsupported container action")
	}
	if err != nil && ctx.Err() != nil {
		// An interrupted or timed-out run may have changed the target.
		return errors.Join(err, ctx.Err())
	}
	return err
}

// ManagedOutcomeUnknown reports whether err leaves the result of a Dill
// operation undetermined. Such errors must never be shown as success or as a
// definite failure.
func ManagedOutcomeUnknown(err error) bool {
	var op *dill.OperationError
	var hist *dill.OperationHistoryError
	var deliver *dill.OperationDeliveryError
	switch {
	case errors.Is(err, dill.ErrProcessUnknown), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return true
	case errors.As(err, &hist), errors.As(err, &deliver):
		return true
	case errors.As(err, &op):
		return op.Invocation.Status == "unknown"
	}
	return false
}
