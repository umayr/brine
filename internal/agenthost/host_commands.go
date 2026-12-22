package agenthost

import (
	"context"
	"errors"
	"fmt"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/hosthelper"
)

// HostCommands runs the host commands that snapshot blocks name, through the
// host helper. It is Dill's host.SnapshotRunner.
type HostCommands struct {
	Client hosthelper.Client
	Logf   func(format string, args ...any)
}

var _ host.SnapshotRunner = HostCommands{}

// NewHostCommands is the runner for the helper on socket, or nil without one,
// which means no host command is run. Nothing is asked of the helper here.
func NewHostCommands(socket string, logf func(format string, args ...any)) host.SnapshotRunner {
	if socket == "" {
		return nil
	}
	return HostCommands{Client: hosthelper.Client{Socket: socket}, Logf: logf}
}

// operationRemove is Dill's word for a removal, which its host package does not
// export yet.
const operationRemove host.SnapshotOperation = "remove"

// helperOperation is the helper's word for what Dill asks. The helper itself
// refuses a removal by a command its owner has not marked for it.
func helperOperation(op host.SnapshotOperation) (hosthelper.Operation, error) {
	switch op {
	case host.SnapshotOperationSave:
		return hosthelper.Save, nil
	case host.SnapshotOperationRestore:
		return hosthelper.Restore, nil
	case operationRemove:
		return hosthelper.Remove, nil
	}
	return "", fmt.Errorf("the operation %q is not supported", op)
}

// Allowed reports whether the helper would run name for this stack. A no from
// the helper is false with no error; not getting an answer is an error. Both are
// logged, since Dill's check does not say why.
func (h HostCommands) Allowed(ctx context.Context, name, stack string, op host.SnapshotOperation) (bool, error) {
	operation, err := helperOperation(op)
	if err == nil {
		err = h.Client.Allowed(ctx, name, stack, operation)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, hosthelper.ErrRefused) && !errors.Is(err, hosthelper.ErrMalformed) {
			h.Logf("host command %q for stack %q: cannot ask the host helper: %v", name, stack, err)
			return false, err
		}
	}
	h.Logf("host command %q for stack %q is not allowed: %v", name, stack, err)
	return false, nil
}

// Run runs a command once. The helper never runs a run ID twice, and a request
// is not sent again: without an answer the run is unknown. A request of which
// nothing was sent never started, as one the helper records as not started.
func (h HostCommands) Run(ctx context.Context, run host.HostRun) (host.HostRunState, error) {
	operation, err := helperOperation(run.Operation)
	if err != nil {
		return host.HostUnknown, err
	}
	out, err := h.Client.Run(ctx, hosthelper.Request{
		RunID: run.ID, RequestID: run.RequestID, Name: run.Name, Operation: operation,
		SnapshotID: run.SnapshotID, Stack: run.Stack, Service: run.Service,
	})
	if errors.Is(err, hosthelper.ErrNotSent) {
		h.Logf("host command run %s: %v", run.ID, err)
		return host.HostNotStarted, nil
	}
	return h.state(run.ID, out, err)
}

// Lookup says what became of a run. No record of it is an error.
func (h HostCommands) Lookup(ctx context.Context, runID string) (host.HostRunState, error) {
	out, err := h.Client.Lookup(ctx, runID)
	return h.state(runID, out, err)
}

// Cancel asks a run to stop. Nil means the helper has it: a run that has not
// started never will.
func (h HostCommands) Cancel(ctx context.Context, runID string) error {
	_, err := h.Client.Cancel(ctx, runID)
	if err != nil {
		h.Logf("host command run %s: cannot cancel: %v", runID, err)
	}
	return err
}

// state maps the helper's answer to Dill's state. An error or a state this does
// not know is unknown.
func (h HostCommands) state(runID string, out hosthelper.Outcome, err error) (host.HostRunState, error) {
	if err != nil {
		h.Logf("host command run %s: %v", runID, err)
		return host.HostUnknown, err
	}
	state := host.HostUnknown
	switch out.State {
	case hosthelper.Succeeded:
		state = host.HostSucceeded
	case hosthelper.Failed:
		state = host.HostFailed
	case hosthelper.Stopped:
		state = host.HostStopped
	case hosthelper.Running:
		state = host.HostRunning
	case hosthelper.NotStarted:
		state = host.HostNotStarted
	}
	if state != host.HostSucceeded {
		h.Logf("host command run %s: %s %s", runID, state, out.Detail)
	}
	return state, nil
}
