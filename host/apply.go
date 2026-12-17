package host

import (
	"context"
	"time"
)

// ApplyRequest runs a reviewed request.
type ApplyRequest struct {
	// RequestID is 32 lowercase hexadecimal characters, random, chosen by the
	// caller and saved by it before the call.
	RequestID string
	Request   Request
	// Digest is the Digest of the Plan of the same Request.
	Digest string
}

// EventKind is a step of an operation.
type EventKind string

const (
	EventOperationStarted EventKind = "operation_started" // lock held, review confirmed
	EventResourceStarted  EventKind = "resource_started"
	EventResourceFinished EventKind = "resource_finished"
	EventResourceFailed   EventKind = "resource_failed"
	EventResourceWaiting  EventKind = "resource_waiting" // for health or a job
	// EventResourceProgress reports a long step, such as a pull. These may be
	// rate-limited or dropped.
	EventResourceProgress  EventKind = "resource_progress"
	EventOperationFinished EventKind = "operation_finished"
)

// Event reports progress. It never carries job or container output.
type Event struct {
	// Seq starts at 1 and increases by one for each event of a request.
	Seq       uint64
	RequestID string
	Time      time.Time
	Kind      EventKind
	Resource  *Resource // nil for operation events
	Verb      Verb
	Reason    Reason // set on EventResourceFailed
	// Detail is short engine text, set on EventResourceFailed and
	// EventResourceProgress only. At most [MaxDetailBytes].
	Detail string
}

// Apply runs a reviewed request and returns when it has ended.
//
// The error is nil only when the outcome is succeeded. Otherwise it is an
// [*Error] with the same reason as the Result, and the Result is still filled
// in. If the request could not be journaled, the reason is
// [ReasonStateUnavailable] and nothing ran.
//
// Repeating a recorded RequestID with the same request runs nothing and returns
// its current record, which may still be [OutcomeRunning].
//
// events may be nil. It is called from one goroutine, in Seq order. It never
// holds up the operation: a callback that falls behind misses events, which
// shows as a gap in Seq. A panic in it is recovered and ignored. Apply waits
// for the last call to return.
func (h *Host) Apply(ctx context.Context, request ApplyRequest, events func(Event)) (Result, error) {
	return Result{}, ErrNotImplemented
}
