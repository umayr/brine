package host

// Reason is a fixed code for a refusal or failure. New codes may be added, so
// callers treat one they do not know as a failure of its outcome.
type Reason string

const (
	// The request.
	ReasonInvalidRequest  Reason = "invalid_request"
	ReasonUnsupported     Reason = "unsupported" // by this engine or host
	ReasonRequestIDReused Reason = "request_id_reused"
	ReasonFenced          Reason = "fenced"
	ReasonNotFound        Reason = "not_found"

	// The recipe.
	ReasonEvaluationFailed Reason = "evaluation_failed"
	ReasonInvalidConfig    Reason = "invalid_config"

	// Checked before the first change.
	ReasonReviewChanged          Reason = "review_changed"
	ReasonStackBusy              Reason = "stack_busy"
	ReasonStackBlocked           Reason = "stack_blocked"
	ReasonOwnershipConflict      Reason = "ownership_conflict"
	ReasonPrivilegeRequired      Reason = "privilege_required"
	ReasonBrokerManaged          Reason = "broker_managed"
	ReasonSecretFileUnavailable  Reason = "secret_file_unavailable"
	ReasonSecretFileExternal     Reason = "secret_file_external" // not written by Dill
	ReasonSecretFilesUnsupported Reason = "secret_files_unsupported"
	ReasonStateUnavailable       Reason = "state_unavailable"

	// While running.
	ReasonEngineUnavailable Reason = "engine_unavailable"
	ReasonEngineError       Reason = "engine_error"
	ReasonImageUnavailable  Reason = "image_unavailable"
	ReasonUnhealthy         Reason = "unhealthy"
	ReasonJobFailed         Reason = "job_failed"
	ReasonJobRequired       Reason = "job_required" // a manual job has not succeeded
	ReasonTimeout           Reason = "timeout"
	ReasonCancelled         Reason = "cancelled"
	ReasonInterrupted       Reason = "interrupted" // the process ended
	ReasonInternal          Reason = "internal"
)

// Error is the error of every failed call. It holds codes and names, never
// values or the text of an engine or evaluator message.
type Error struct {
	Reason Reason
	// BlockingRequestID is the unknown operation behind ReasonStackBlocked.
	BlockingRequestID string
	// Secrets lists the files behind ReasonSecretFileUnavailable.
	Secrets []SecretState
	// Locations are where evaluating the recipe failed, when Pkl said.
	Locations []Location
}

// Location is a line of a file, relative to Recipe.Root.
type Location struct {
	File string
	Line int
}

// Error returns a fixed text naming the reason.
func (e *Error) Error() string { return "dill host: " + string(e.Reason) }
