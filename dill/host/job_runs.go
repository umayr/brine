package host

import "time"

// JobRunState is where a run of a job is. Of these only JobRunUnknown is not
// certain: the engine answered, and the run's container is gone or it lost how it
// ended. An engine that does not answer is an error of the call and changes no run.
type JobRunState string

const (
	// JobRunWaiting is a run that was asked for and has not started: WaitsFor
	// says what is in its way.
	JobRunWaiting   JobRunState = "waiting"
	JobRunRunning   JobRunState = "running"
	JobRunSucceeded JobRunState = "succeeded"
	// JobRunFailed is a run whose last attempt failed, or that could not start and
	// has no Started: Reason says why.
	JobRunFailed JobRunState = "failed"
	// JobRunStopped is a run that a person or a deploy ended: StoppedBy says who.
	JobRunStopped JobRunState = "stopped"
	// JobRunUnknown marks the job and not its stack, which goes on.
	JobRunUnknown JobRunState = "unknown"
)

// Ended is whether nothing more comes of the run.
func (s JobRunState) Ended() bool { return s != JobRunWaiting && s != JobRunRunning }

// JobRunCause is why a run was started.
type JobRunCause string

const (
	JobRunByPerson   JobRunCause = "person"
	JobRunBySchedule JobRunCause = "schedule"
	// JobRunAfterJob is a run that another job's afterJobs asked for.
	JobRunAfterJob JobRunCause = "after_job"
	// JobRunAfterDeploy is a run in place of one that a deploy stopped.
	JobRunAfterDeploy JobRunCause = "after_deploy"
)

// JobOnDeploy is what a deploy does with a run that it is in the way of.
type JobOnDeploy string

const (
	// JobAsk leaves it to the person who deploys; an automatic deploy waits.
	JobAsk JobOnDeploy = "ask"
	// JobRestart stops the run, and starts the job again after the deploy.
	JobRestart JobOnDeploy = "restart"
	// JobWait never stops it: the deploy waits until it has ended.
	JobWait JobOnDeploy = "wait"
)

// JobRunRecord is one run of a job, with all of its attempts. Dill keeps it on
// the host, apart from the container, which the next run removes.
type JobRunRecord struct {
	ID    string // the request that asked for it
	Stack string
	Job   string
	Cause JobRunCause
	// Actor is who asked, as the caller named them. Of a schedule it is empty.
	Actor string
	State JobRunState
	// Reason is why it failed. One that ran has ReasonExited, ReasonTimeout or
	// ReasonOutOfMemory. One that could not start has ReasonImageUnavailable,
	// ReasonSecretFileUnavailable, ReasonJobFailed for a job it needs,
	// ReasonUnhealthy for a service it needs, ReasonCheckFailed for a volume, folder
	// or network that is missing, or the engine's ReasonEngineError.
	Reason Reason
	// About is what Reason is about, where that is not the job itself: the image,
	// volume, folder, network, secret file, service or other job.
	About *Resource
	// Detail is one line in plain words, without secret values, at most
	// [MaxDetailBytes].
	Detail string
	// Deploy is the request whose recipe it runs.
	Deploy string
	// Attempt is the one that runs or ran last, from 1, of Attempts.
	Attempt, Attempts int
	// Asked is when it was asked for. Started and Ended are the engine's times of
	// the last attempt, and zero where it has none.
	Asked, Started, Ended time.Time
	// ExitCode is nil unless the engine told it.
	ExitCode  *int
	Container string // the last attempt's full ID
	// WaitsFor is what holds back a waiting run: a service, a job or a request.
	WaitsFor *Resource
	// StoppedBy is who stopped it, or, with StoppedByDeploy, which request.
	// Replacement is the run that was started in its place.
	StoppedBy, StoppedByDeploy, Replacement string
	// Log is whether its output is kept, and LogCut whether only its end is.
	Log, LogCut bool
}

// Length is how long the last attempt ran by the engine's times, or 0 where
// they do not say.
func (r JobRunRecord) Length() time.Duration {
	if r.Started.IsZero() || !r.Ended.After(r.Started) {
		return 0
	}
	return r.Ended.Sub(r.Started)
}

// JobStatus is a job of a stack as it was last deployed, for a list of them.
type JobStatus struct {
	Name     string
	Manual   bool
	OnDeploy JobOnDeploy
	Timeout  time.Duration // 0 for none
	// Current is the run that waits or runs, and Last the newest that ended.
	Current, Last *JobRunRecord
	// Succeeded is when it last did, and zero when it never did here. Usual is the
	// median length of its last successes, and 0 without one. Both are kept with
	// the job, so that failed runs do not push them out.
	Succeeded time.Time
	Usual     time.Duration
	// Skipped is how many of its times were left out since the last run that
	// started, as it still ran, and SkippedAt the newest of them.
	Skipped   int
	SkippedAt time.Time
}
