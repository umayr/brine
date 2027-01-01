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
	// Logins sign in the pulls of images whose [LoginRegistry] has one. They are
	// used by this call only: they are no part of Digest, the journal, an event
	// or an error, so they need not be those of an earlier call. A pull without
	// one has the logins the engine has itself.
	//
	// Before the first pull from a registry with one, [CheckLogin] asks it; a
	// login it blocks is not given to the engine and fails the pull. The engine
	// then sends the login itself, to the registry and to the token service that
	// names. Docker also sends the one for docker.io to the mirrors its daemon is
	// configured with.
	Logins []Login `json:"-"`
	// StopRuns are [PlanRun.Run] of the runs that the person agreed to stop,
	// at most 100. It is used by this call only and no part of Digest, as
	// Logins. Only a chain with [JobAsk] needs to be named; an ID of no run that
	// is in the way, or of one that has ended, is ignored.
	StopRuns []string
	// StopAnyway names services that the person agreed to stop without asking
	// their canStop jobs, at most 100. It is no part of the Digest.
	StopAnyway []string
	// Cause and Actor say why the run of [Request.JobName] was asked for, and by
	// whom, in at most 200 bytes. Only [JobStart] takes them, and they go into
	// that run's record: the runs before it are [JobRunAfterJob]. Cause is
	// [JobRunByPerson], which empty means, [JobRunBySchedule] or
	// [JobRunAfterDeploy]. They are no part of Digest.
	Cause JobRunCause
	Actor string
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
