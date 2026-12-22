package host

import "time"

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
