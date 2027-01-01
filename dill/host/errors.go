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
	// ReasonSecretUnavailable is a recipe that needs a secret or a secret
	// source that is not available. Detail is the fixed text "Secret
	// configuration or source unavailable.", and nothing more is said of why.
	ReasonSecretUnavailable Reason = "secret_unavailable"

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
	// ReasonImagesUnknown is [Host.KeptImages] where a stack has containers and
	// Dill has not noted the images its recipe names; Detail names the stack.
	// Planning it once notes them.
	ReasonImagesUnknown Reason = "images_unknown"
	// ReasonBindConflict is a file Dill would ship into BindRoot that the host
	// has with other content that Dill did not put there, or a path that is the
	// wrong kind. Nothing is changed. Detail names the paths, relative to
	// BindRoot.
	ReasonBindConflict Reason = "bind_conflict"
	// ReasonDataLeftBehind is a container whose bind source would move from a
	// path that holds data to one that is missing, empty or does not keep that
	// data as it is. Nothing is changed. Detail names both paths and says to move
	// the data first, or move the old path aside to leave it behind.
	ReasonDataLeftBehind Reason = "data_left_behind"

	// ReasonUpdateInterrupted is a stack where an update with [Request.Rollback]
	// or [Request.TakeOver] was killed before it could put the previous
	// containers back or remove them. Nothing is changed. A [Recover] settles
	// it, or dill recover on the host.
	ReasonUpdateInterrupted Reason = "update_interrupted"
	// ReasonCheckFailed is an Apply where a [Check] failed under the locks.
	// Nothing is changed. Checks lists those that failed, and Detail names
	// them.
	ReasonCheckFailed Reason = "check_failed"
	// ReasonNotNow is an Apply that would stop a service whose canStop job said
	// "not now", or could not be asked. Nothing is changed. NotNow lists every
	// such service, and [ApplyRequest.StopAnyway] goes ahead without asking.
	ReasonNotNow Reason = "not_now"
	// ReasonSnapshotFailed is a save that did not succeed, so its service was
	// not replaced; see Detail.
	ReasonSnapshotFailed Reason = "snapshot_failed"
	// ReasonDataUnknown is a service a restore left with unknown data: restore
	// it again or name it in [Request.AcceptData].
	ReasonDataUnknown Reason = "data_unknown"

	// ReasonStackMoving is a stack that a move has marked here: Detail says why
	// and MoveID names the move.
	ReasonStackMoving Reason = "stack_moving"
	// ReasonMoveState is a call that the move is not ready for, or past; see
	// Detail.
	ReasonMoveState Reason = "move_state"
	// ReasonCopyFailed is a copy of a move that did not complete, and
	// ReasonCopyDiffers one that is not what the old host sent. Neither leaves
	// data on the new host that anything takes for a copy.
	ReasonCopyFailed  Reason = "copy_failed"
	ReasonCopyDiffers Reason = "copy_differs"

	// ReasonFileRefused is a file of a stack that is not read: a link, a device,
	// one over the limit or one that changed meanwhile. Detail says which.
	ReasonFileRefused Reason = "file_refused"
	// ReasonReadFailed is a listing or a read of a stack's data that did not
	// complete.
	ReasonReadFailed Reason = "read_failed"
	// ReasonLogUnavailable is [Host.JobLog] of a run that has not ended whose
	// output cannot be shown: Detail says why. It is not ReasonNotFound.
	ReasonLogUnavailable Reason = "log_unavailable"

	// While running.
	ReasonEngineUnavailable Reason = "engine_unavailable"
	ReasonEngineTooOld      Reason = "engine_too_old" // Detail names both versions
	ReasonEngineError       Reason = "engine_error"
	ReasonImageUnavailable  Reason = "image_unavailable"
	ReasonUnhealthy         Reason = "unhealthy" // did not become ready: unhealthy, crash-looping, or exited and not restarted; see Detail
	ReasonJobFailed         Reason = "job_failed"
	ReasonJobRequired       Reason = "job_required" // a manual job has not succeeded
	// ReasonJobRunning is a run asked for while the job runs or waits to: it never
	// runs beside itself, and no second run is queued.
	ReasonJobRunning  Reason = "job_running"
	ReasonTimeout     Reason = "timeout"
	ReasonCancelled   Reason = "cancelled"
	ReasonInterrupted Reason = "interrupted" // the process ended
	ReasonInternal    Reason = "internal"

	// ReasonExited and ReasonOutOfMemory are only the Cause of a [Step]: the
	// container ended by itself, or the engine says it was killed for its memory.
	ReasonExited      Reason = "exited"
	ReasonOutOfMemory Reason = "out_of_memory"
)

// MaxDetailBytes bounds every Detail field. Longer text is cut.
const MaxDetailBytes = 4096

// Error is the error of every failed call. Callers branch on Reason only.
type Error struct {
	Reason Reason
	// Detail is engine or evaluator text, at most [MaxDetailBytes]. See the
	// package documentation for what is removed from it.
	Detail string
	// BlockingRequestID is the unknown operation behind ReasonStackBlocked.
	BlockingRequestID string
	// Secrets lists the files behind ReasonSecretFileUnavailable.
	Secrets []SecretState
	// Diagnostics are where evaluating the recipe failed, when Pkl said.
	Diagnostics []Diagnostic
	// Checks lists what failed, for ReasonCheckFailed, and what the engine
	// lacks for a recipe it refuses with ReasonEngineError.
	Checks []Check
	// DataUnknown says, for ReasonDataUnknown, whose data is unknown.
	DataUnknown []DataUnknown
	// MoveID is the move behind ReasonStackMoving.
	MoveID string
	// Job is the manual job behind ReasonJobRequired.
	Job string
	// Held are, of a refused [Up], the containers that could be taken over.
	Held []Held
	// NotNow are the services behind ReasonNotNow, in name order.
	NotNow []NotNow
}

// NotNow is a service that is not to be stopped now, see "Asking before a
// stop".
type NotNow struct {
	Service string
	// Job is the canStop job that said no, the first of the service's to do so.
	Job string
	// CheckFailed says that the job could not be asked or did not answer in
	// time, rather than that it said "not now". Either counts as no.
	CheckFailed bool
	// Said is the last line the job printed, or why there is none: one line of
	// at most 200 characters, without control characters and with known secret
	// values removed. It is a container's output, and so untrusted.
	Said string
}

// Error returns a fixed text naming the reason, without Detail, so that logging
// an error does not log configuration values.
func (e *Error) Error() string { return "dill host: " + string(e.Reason) }
