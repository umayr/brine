package host

import (
	"time"

	"github.com/umayr/brine/dill/internal/config"
)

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

// JobLogState is whether what a run wrote is kept.
type JobLogState string

const (
	// JobLogNone is a run that has not ended, or that never ran.
	JobLogNone JobLogState = ""
	JobLogKept JobLogState = "kept"
	// JobLogCut is one of which only the end is kept.
	JobLogCut JobLogState = "cut"
	// JobLogUnavailable is one that could not be read, or not be made safe to
	// keep, which is not the same as a run that wrote nothing.
	JobLogUnavailable JobLogState = "unavailable"
)

// JobRunRecord is one run of a job, with all of its attempts. Dill keeps it on
// the host, apart from the container, which the next run removes. Its form in
// JSON is the one on the disk, and only gets new fields.
type JobRunRecord struct {
	ID    string      `json:"id"` // the request that asked for it
	Job   string      `json:"job"`
	Cause JobRunCause `json:"cause"`
	// Actor is who asked, as the caller named them. Of a schedule it is empty.
	Actor string      `json:"actor,omitempty"`
	State JobRunState `json:"state"`
	// Reason is why it failed. One that ran has ReasonExited, ReasonTimeout or
	// ReasonOutOfMemory. One that could not start has ReasonImageUnavailable,
	// ReasonSecretFileUnavailable, ReasonJobFailed for a job it needs,
	// ReasonUnhealthy for a service it needs, ReasonCheckFailed for a volume, folder
	// or network that is missing, or the engine's ReasonEngineError.
	Reason Reason `json:"reason,omitempty"`
	// About is what Reason is about, where that is not the job itself: the image,
	// volume, folder, network, secret file, service or other job.
	About *Resource `json:"about,omitempty"`
	// Detail is one line in plain words, without secret values, at most
	// [MaxJobDetailBytes].
	Detail string `json:"detail,omitempty"`
	// Deploy is the request whose recipe it runs.
	Deploy string `json:"deploy,omitempty"`
	// Attempt is the one that runs or ran last, from 1, of Attempts.
	Attempt  int `json:"attempt,omitempty"`
	Attempts int `json:"attempts,omitempty"`
	// Asked is when it was asked for. Started and Ended are the engine's times of
	// the last attempt, and zero where it has none.
	Asked   time.Time `json:"asked"`
	Started time.Time `json:"started,omitzero"`
	Ended   time.Time `json:"ended,omitzero"`
	// ExitCode is nil unless the engine told it.
	ExitCode  *int   `json:"exitCode,omitempty"`
	Container string `json:"container,omitempty"` // the last attempt's full ID
	// WaitsFor is what holds back a waiting run: a service, a job or a request.
	WaitsFor *Resource `json:"waitsFor,omitempty"`
	// StoppedBy is who stopped it, or StoppedByDeploy the request that did.
	StoppedBy       string `json:"stoppedBy,omitempty"`
	StoppedByDeploy string `json:"stoppedByDeploy,omitempty"`
	// ReplacementDue is set on the last run of a chain that a request stopped,
	// unless it was a stop, down, rm or teardown: the job is to be started again
	// with [JobStart], which Dill does not do by itself. Replacement is then the
	// run that was started in its place.
	ReplacementDue bool        `json:"replacementDue,omitempty"`
	Replacement    string      `json:"replacement,omitempty"`
	Log            JobLogState `json:"log,omitempty"`
}

// stopped is whether someone, or a request, has asked for the run to be stopped.
func (r JobRunRecord) stopped() bool { return r.StoppedBy != "" || r.StoppedByDeploy != "" }

// MaxJobDetailBytes bounds the Detail of a run.
const MaxJobDetailBytes = 512

// Length is how long the last attempt ran by the engine's times, or 0 where
// they do not say.
func (r JobRunRecord) Length() time.Duration {
	if r.Started.IsZero() || !r.Ended.After(r.Started) {
		return 0
	}
	return r.Ended.Sub(r.Started)
}

// JobSchedule is when Brine runs a job, or saves a service's data, by itself.
// The zero one is no schedule.
type JobSchedule struct {
	// Every is how often, counted from At or from midnight, and 0 for a daily or
	// weekly run.
	Every time.Duration `json:"every,omitempty"`
	// At is a time of day, "HH:MM", and Day the weekday of a weekly run.
	At  string `json:"at,omitempty"`
	Day string `json:"day,omitempty"`
	// Zone is an IANA name. Without one the time zone is that of Brine's
	// settings.
	Zone string `json:"zone,omitempty"`
}

// Check refuses what no recipe can say, the zero one too.
func (s JobSchedule) Check() error { return config.CheckSchedule(s.Every, s.At, s.Day, s.Zone) }

// JobStatus is a job of a stack as it was last deployed, for a list of them.
type JobStatus struct {
	Name     string
	Manual   bool
	OnDeploy JobOnDeploy
	Timeout  time.Duration // 0 for none
	Schedule JobSchedule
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
	// Removed is a job that the last up no longer had, listed for its run.
	Removed bool
}
