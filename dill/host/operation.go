package host

import "context"

// Outcome is how an operation ended.
type Outcome string

const (
	OutcomeRunning Outcome = "running" // not ended yet
	// OutcomeSucceeded: everything the review listed was done.
	OutcomeSucceeded Outcome = "succeeded"
	// OutcomeDeclined: Dill refused before any change.
	OutcomeDeclined Outcome = "declined"
	// OutcomeCancelled: the context ended, and the result of every started
	// step is known.
	OutcomeCancelled Outcome = "cancelled"
	// OutcomeFailed: a step failed, and the result of every started step is
	// known. Some changes may have been made.
	OutcomeFailed Outcome = "failed"
	// OutcomeUnknown: Dill cannot tell what the engine did. Inspect the target.
	OutcomeUnknown Outcome = "unknown"
)

// ResourceState is what happened to one resource.
type ResourceState string

const (
	ResourceDone         ResourceState = "done"
	ResourceFailed       ResourceState = "failed"
	ResourceUnknown      ResourceState = "unknown"
	ResourceNotAttempted ResourceState = "not_attempted"
	ResourceKept         ResourceState = "kept" // retained on purpose, not a failure
	// ResourceSkipped is a step the request said to leave out.
	ResourceSkipped ResourceState = "skipped"
	// ResourceNotNeeded is a step there turned out to be nothing to do for.
	ResourceNotNeeded ResourceState = "not_needed"
	// ResourceRestored: the update failed, and the container that was replaced
	// is back, as it was. ContainerID and ImageID are its own. Only a request
	// with [Request.Rollback] or [Request.TakeOver] has it.
	ResourceRestored ResourceState = "restored"
)

// ResourceResult is one resource of an operation.
type ResourceResult struct {
	Resource Resource
	Verb     Verb
	State    ResourceState
	Reason   Reason // set when State is failed or unknown
	// Detail is engine text about a failed or unknown resource, at most
	// [MaxDetailBytes].
	Detail string
	// ContainerID and ImageID are what the engine ran, when known. The ImageID
	// of a [JobRun] is that of the container the job ran in, its last if it had
	// more than one attempt, whether or not it succeeded, and can be given back
	// as it is in [Request.JobImages]. It is empty when no container was made or
	// it could not be read.
	ContainerID string
	ImageID     string
	// Stopped and Restarted are of a [Snapshot]: a save, a restore or, for
	// Stopped, a removal. Each is true only when proven: false means not known, never no.
	//
	// Stopped: nothing of its command is left running. It ended by itself, never
	// started, or was confirmed stopped after a timeout or a cancel.
	Stopped bool
	// Restarted: the service was stopped for it, it failed, and the engine
	// confirmed that the service's old container is running again, with every
	// dependent a restore stopped. Detail names a dependent that is not.
	Restarted bool
}

// Result is the record of one request.
type Result struct {
	RequestID string
	Stack     string
	Action    Action
	// EngineID is the engine the request ran against. It is empty for a fenced
	// ID.
	EngineID  string
	Outcome   Outcome
	Reason    Reason // empty when running or succeeded
	Resources []ResourceResult
	// Steps are what the request did, in the order it ended, and then what it
	// is doing. A record an earlier version wrote has none, and neither has an
	// old one.
	Steps []Step
	// Events is the Seq of the last event so far.
	Events uint64
	// Acknowledged means an operator accepted an unknown outcome.
	Acknowledged bool
}

// Status returns the record of a request, including after a restart. While the
// request runs, the record holds the resource results so far. An ID
// Dill has not seen is an [*Error] with [ReasonNotFound]. That does not prove
// the request will never arrive; use [Host.Fence] for that. Events are not
// replayed.
//
// An operation is running from the moment it is recorded, which is before it
// has changed anything. Records are kept for the life of the state folder.
func (h *Host) Status(ctx context.Context, requestID string) (Result, error) {
	res, err := result(h.state.Lookup(ctx, requestID))
	if run, ok := h.live.Load(requestID); ok && err == nil && res.Outcome == OutcomeRunning {
		// The journal has them as they were at its last write.
		a := run.(*applyRun)
		a.with(func() { res.Steps = a.did.list(true) })
	}
	return res, err
}

// Fence records an unseen request ID as declined with [ReasonFenced], so that
// it can never run, and returns that record. For an ID already recorded it
// changes nothing and returns the existing record. It does not cancel.
func (h *Host) Fence(ctx context.Context, requestID string) (Result, error) {
	return result(h.state.Fence(ctx, requestID))
}

// Acknowledge unblocks a stack after an operation with an unknown outcome, once
// someone has inspected the target. It records the operator's word: the outcome
// stays unknown, nothing is retried or replayed, and Dill does not check the
// engine. An operation still running is refused with [ReasonStackBusy], and one
// that does not block with [ReasonInvalidRequest].
func (h *Host) Acknowledge(ctx context.Context, requestID string) (Result, error) {
	return result(h.state.Accept(ctx, requestID))
}
