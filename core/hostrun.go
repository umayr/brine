package core

import (
	"context"
	"time"
)

// SnapshotOperation is what a host command is run for.
type SnapshotOperation string

// The operations.
const (
	// SnapshotOperationSave saves a service's data.
	SnapshotOperationSave SnapshotOperation = "save"
	// SnapshotOperationRestore puts a snapshot back.
	SnapshotOperationRestore SnapshotOperation = "restore"
	// SnapshotOperationRemove deletes a stored snapshot, and nothing else. A
	// run of it succeeds only when nothing is left of the snapshot, also when
	// it was already gone.
	SnapshotOperationRemove SnapshotOperation = "remove"
)

// HostRunState is what a [SnapshotRunner] says of a run.
type HostRunState string

// The states of a run.
const (
	HostSucceeded HostRunState = "succeeded"
	HostFailed    HostRunState = "failed"
	// HostStopped is a run that gave no result, of which every process has
	// ended. Its data is not to be relied on: a restore treats it as unknown.
	HostStopped HostRunState = "stopped"
	// HostUnknown is a run that may still be writing.
	HostUnknown HostRunState = "unknown"
	// HostRunning is a run that has not ended.
	HostRunning HostRunState = "running"
	// HostNotStarted is a run that never started and never will: one cancelled
	// before it did, or refused before it started.
	HostNotStarted HostRunState = "not_started"
)

// ended reports a state that proves no process of the run is left.
func (s HostRunState) ended() bool {
	return s == HostSucceeded || s == HostFailed || s == HostStopped
}

// Stopped reports a state that proves nothing of the run can still write.
func (s HostRunState) Stopped() bool { return s.ended() || s == HostNotStarted }

// HostRun is one command to run on the host.
type HostRun struct {
	// ID is known before the run starts, so that it can be looked up after a
	// crash.
	ID string
	// SnapshotID is what is saved, restored or removed. For a save it is ID.
	SnapshotID string
	RequestID  string
	// Name is the recipe's name for the command.
	Name      string
	Stack     string
	Service   string
	Operation SnapshotOperation
}

// SnapshotRunner runs the host commands a recipe names. No command line,
// output, variable or secret passes through it. Its methods must return when
// their context ends.
type SnapshotRunner interface {
	// Allowed reports whether a name may be used for a stack and an operation.
	// It changes nothing.
	Allowed(ctx context.Context, name, stack string, op SnapshotOperation) (bool, error)
	// Run runs a command once and returns [HostSucceeded], [HostFailed],
	// [HostStopped], [HostUnknown] or [HostNotStarted]. An error, whatever
	// state comes with it, or any other state, is [HostUnknown].
	//
	// Return HostNotStarted only if the request to run was never sent, or the
	// runner has recorded that it refused to start the command. It is taken at
	// its word, with no Cancel or Lookup: a wrong one lets the service start
	// beside a command that is writing its data.
	Run(ctx context.Context, run HostRun) (HostRunState, error)
	// Lookup says what became of a run and changes nothing. A run it has no
	// record of is an error, which proves nothing.
	Lookup(ctx context.Context, runID string) (HostRunState, error)
	// Cancel asks a run to stop. Once it returns nil, a run that has not
	// started never does.
	Cancel(ctx context.Context, runID string) error
}

var (
	// hostStopTimeout bounds how long a cancelled run is waited for.
	hostStopTimeout = time.Minute
	hostPoll        = time.Second
)

// StopHostRun cancels a run and waits, for a bounded time, to learn that it has
// stopped. The state is the last the runner gave, and stopped reports whether
// it proves that nothing of the run can still write. After a Cancel that
// failed, only a run that is seen to have ended does.
func StopHostRun(ctx context.Context, runner SnapshotRunner, runID string) (state HostRunState, stopped bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), hostStopTimeout)
	defer cancel()
	cancelled := runner.Cancel(ctx, runID) == nil
	for {
		state, err := runner.Lookup(ctx, runID)
		switch {
		case err != nil:
			return HostUnknown, false
		case state.ended() || cancelled && state == HostNotStarted:
			return state, true
		case state != HostRunning:
			return state, false
		}
		select {
		case <-ctx.Done():
			return state, false
		case <-time.After(hostPoll):
		}
	}
}
