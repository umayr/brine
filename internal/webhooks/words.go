package webhooks

// The words of records, events and the API. Each is stored and sent as it is
// here, so none can change.

// RequestStatus is where a queued request is.
type RequestStatus string

const (
	StatusAccepted  RequestStatus = "accepted" // queued
	StatusRunning   RequestStatus = "running"
	StatusCompleted RequestStatus = "completed" // ran, whatever the outcome
	StatusRejected  RequestStatus = "rejected"  // refused, and nothing was sent
	StatusCancelled RequestStatus = "cancelled" // left the queue without a run
	StatusUnknown   RequestStatus = "unknown"   // holds its stack
	StatusResolved  RequestStatus = "resolved"  // was unknown until it was inspected
	// StatusSent is a result's status when the deploy it sent has no final answer
	// yet. The request stays running until Settle says how it ended.
	StatusSent RequestStatus = "sent"
	// StatusWaiting is a request held by a run of a job: it holds nothing, and is
	// queued again once the run has ended.
	StatusWaiting RequestStatus = "waiting"
)

// Outcome is what an operation reported.
type Outcome string

const (
	OutcomeSuccess     Outcome = "success"
	OutcomeFailure     Outcome = "failure"
	OutcomeUnknown     Outcome = "unknown"
	OutcomeUnavailable Outcome = "unavailable" // nothing ran
)

// Availability says whether a reading has a value. An empty one was reported.
type Availability string

const (
	Reported      Availability = "reported"
	Unavailable   Availability = "unavailable"
	NotConfigured Availability = "not_configured"
	Empty         Availability = "empty"
)

// DeliveryStatus is where an event is on its way to an endpoint.
type DeliveryStatus string

const (
	DeliveryPending   DeliveryStatus = "pending"
	DeliverySending   DeliveryStatus = "sending"
	DeliveryDelivered DeliveryStatus = "delivered"
	DeliveryExhausted DeliveryStatus = "exhausted"
	DeliveryCancelled DeliveryStatus = "cancelled"
)

// WorkerState is what Health says of a worker.
type WorkerState string

const (
	WorkerRunning     WorkerState = "running"
	WorkerStopped     WorkerState = "stopped"
	WorkerFailing     WorkerState = "failing"     // of its storage
	WorkerUnavailable WorkerState = "unavailable" // the last sample failed
	WorkerDisabled    WorkerState = "disabled"
)

// ActionBackup is the action of an operation that saves a stack's data, as its
// events name it. No trigger has it.
const ActionBackup = "backup"

// The events of an operation.
const (
	OperationAccepted  = "operation.accepted"
	OperationStarted   = "operation.started"
	OperationCompleted = "operation.completed"
	OperationRejected  = "operation.rejected"
	OperationUnknown   = "operation.outcome_unknown"
)

// The reasons that this package gives or asks about. Hosts and Dill report others,
// so a reason has no type of its own.
const (
	ReasonTriggerChanged   = "trigger_changed"
	ReasonTriggerRevoked   = "trigger_revoked"
	ReasonQueuedTooLong    = "queued_too_long"
	ReasonWindowEnded      = "window_ended"
	ReasonDispatchAdmitted = "dispatch_admitted"
	ReasonAdmissionDenied  = "admission_denied"
	ReasonUnconfirmed      = "execution_unconfirmed"
	ReasonInvalidResult    = "invalid_execution_result"
	ReasonInspected        = "operator_inspected"
	ReasonUnreadable       = "record_unreadable"
	ReasonNeverStarted     = "restart_before_execution"
	ReasonInterrupted      = "restart_requires_inspection"
	ReasonScheduleDue      = "schedule_due"
	ReasonScheduleMissed   = "schedule_missed"
	ReasonScheduleBusy     = "schedule_busy"
	ReasonQueueFull        = "schedule_queue_full"
	ReasonRunStep          = "run_step"
	ReasonRolledBack       = "rolled_back"
	ReasonApprovalWaiting  = "waiting_for_approval"
	// ReasonRoutineStopped is a routine's queued step that a stop of its run
	// took off the queue.
	ReasonRoutineStopped = "routine_stopped"
	// ReasonStackStopped is a rule leaving a stopped stack stopped, which is
	// somebody's choice and no alert.
	ReasonStackStopped = "stack_stopped"
	// ReasonMaintenance is what acts by itself leaving a stack that Stop all
	// stopped, which is no alert.
	ReasonMaintenance = "stopped_for_maintenance"
	// ReasonNothingRunning is a save skipped since none of its services runs,
	// which is no alert either.
	ReasonNothingRunning = "nothing_running"
	// ReasonJobWaiting is a request that waits for a job, and ReasonReplaced one
	// that newer work took the place of.
	ReasonJobWaiting = "waits_for_job"
	ReasonReplaced   = "replaced"
	// ReasonNotNow is a request that a service said it may not be stopped for:
	// one that waits to ask again, or that gave up.
	ReasonNotNow = "not_now"
)

// Why a delivery was not made, or not yet.
const (
	errorUnconfirmed = "delivery_unconfirmed"
	errorRedelivery  = "operator_redelivery" // asked for by hand, however old
	errorDestination = "destination_denied"
)
