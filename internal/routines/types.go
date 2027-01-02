// Package routines keeps saved routines, steps over several stacks in order,
// and what each run of one did. It does no work of its own: what a step does to
// a stack is an ordinary request of that stack, with all its checks, and a
// routine keeps only the order and each request's ID.
package routines

import (
	"slices"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// The actions a step can have.
const (
	Deploy  = "deploy" // a plan of the stack's files, applied
	Update  = "update"
	Restart = "restart"
	Stop    = "stop"
	Start   = "start"
	Backup  = "backup"
	Job     = "job" // a job of the stack, by name
)

// Actions are all of them, in the order they are offered.
var Actions = []string{Deploy, Update, Restart, Stop, Start, Backup, Job}

// What follows when a stack of a step does not succeed: it failed or was
// refused, its outcome is not known or it waits for a second person. After the
// last two nothing more is sent to that stack.
const (
	StopHere = "stop"     // nothing more is sent
	GoOn     = "continue" // the next stack, and the next step
	Ask      = "ask"      // the run waits until a person says what to do
)

// Bounds. The whole file is rewritten at every change, which these keep small.
const (
	MaxRoutines = 50
	MaxSteps    = 20
	// MaxTargets is over all steps of a routine.
	MaxTargets = 100
	// history is how many runs of a routine are kept.
	history = 10
)

// Routine is a saved routine.
type Routine struct {
	ID       string                  `json:"id"`
	Name     string                  `json:"name"`
	Steps    []Step                  `json:"steps"`
	Schedule *webhooks.DailySchedule `json:"schedule,omitempty"`
	// Version goes up with every change.
	Version   int       `json:"version"`
	UpdatedAt time.Time `json:"updated_at"`
	// FromFile says that the settings file names the routine, so Brine cannot
	// change or delete it.
	FromFile bool `json:"from_file,omitempty"`
	// Written is a digest of the steps as the settings file writes them, by which
	// a run of other steps than the file's is told.
	Written string `json:"written,omitempty"`
	// Host is set on the routine of a host's maintenance: see Maintain.
	Host string `json:"host,omitempty"`
}

// Step does one thing to stacks, one after the other.
type Step struct {
	Action    string   `json:"action"`
	On        []Target `json:"on"`
	OnFailure string   `json:"on_failure"`
}

// Target is a stack of a step, or a job of one. Identity is the stack's in
// triggers, webhooks.StackID, and TargetID is where it deployed when the routine
// was saved, which a scheduled step never leaves.
type Target struct {
	Stack store.StackID `json:"stack"`
	// Name is the stack's name when the routine was saved, to show once it is gone.
	Name     string `json:"name"`
	Identity string `json:"stack_id"`
	TargetID string `json:"target_id,omitempty"`
	// Job is set in a step with the action Job.
	Job string `json:"job,omitempty"`
	// Services are those that ran when Stop all was pressed, none where all did.
	Services []string `json:"services,omitempty"`
	// Waiting are those that were down for their storage then, which nobody
	// stopped.
	Waiting []string `json:"waiting,omitempty"`
	// Since names the request that Stop all stopped the stack with, or that
	// Bring back last failed to start it with. SinceAt is when that ended, for
	// once the request's record is gone.
	Since   string    `json:"since,omitempty"`
	SinceAt time.Time `json:"since_at,omitzero"`
	// Earlier is what an earlier Stop all kept of the stack, which comes back
	// where the new stop is refused or not run.
	Earlier *Target `json:"earlier,omitempty"`
}

// State is where a run or a part of it is.
type State string

// The states of a run.
const (
	Planning State = "planning"
	Planned  State = "planned" // everything is planned and nothing was sent
	Blocked  State = "blocked" // something could not be planned, so nothing can be sent
	Running  State = "running"
	Done     State = "done"
	// Failed is also a run that went on after a failure to its last step.
	Failed      State = "failed"
	Stopped     State = "stopped"     // by a person
	Interrupted State = "interrupted" // Brine stopped in the middle
	// Skipped is a scheduled time that passed without a run, and a stack that an
	// update leaves stopped.
	Skipped State = "skipped"
	// Asking is a run that waits, without a time limit, for a person to say what
	// follows an item that did not succeed.
	Asking State = "asking"
)

// The states of an item, besides Planned, Running, Failed and Skipped.
const (
	Pending   State = "pending"
	UpToDate  State = "up_to_date" // nothing newer, so nothing is sent
	Succeeded State = "succeeded"
	Refused   State = "refused"
	Waiting   State = "waiting" // for a second person
	Unknown   State = "unknown"
	NotRun    State = "not_run"
)

// Cause is what started a run.
type Cause string

const (
	ByPerson   Cause = "person"
	BySchedule Cause = "schedule"
	// ByWebhook is a request to the routine's address. It runs as a schedule
	// does.
	ByWebhook Cause = "webhook"
)

// The answers to an asking run.
const (
	Again = "again" // plan that item again, and send it if it does the same
	Skip  = "skip"  // leave it as it ended, and go on
	End   = "stop"  // stop the run
)

// Person is who plans and starts a run by hand.
type Person struct {
	// By is auth.Who's name, and Name and Via what the audit log records.
	By, Name, Via string
	// Below is the role of an account below owner.
	Below string
	// Grant is kept to ask, after a restart, what the person may do by then. It
	// holds no secret.
	Grant auth.Grant `json:",omitzero"`
}

// Question is what an asking run waits for an answer to. It stays after the
// answer, so that the next question of the run has another number.
type Question struct {
	Number int `json:"number"`
	// Item is the index of the item that did not succeed.
	Item int `json:"item"`
}

// Run is one time that a routine was planned or run. Its items are those of all
// steps in order: a step with three stacks has three.
type Run struct {
	ID      string `json:"id"`
	Version int    `json:"version"` // of the routine
	Cause   Cause  `json:"cause"`
	Person  Person `json:"person,omitzero"`
	// Continues is the run whose remaining items this one does.
	Continues string    `json:"continues,omitempty"`
	At        time.Time `json:"at"`
	Ended     time.Time `json:"ended,omitzero"`
	State     State     `json:"state"`
	Reason    string    `json:"reason,omitempty"`
	Question  Question  `json:"question,omitzero"`
	Items     []Item    `json:"items"`
}

// Item is what a run does to one stack.
type Item struct {
	// Step is the index of its step in the routine.
	Step   int    `json:"step"`
	Action string `json:"action"`
	// Stack is the stack's name when the item was made, and ID the stack's.
	Stack string        `json:"stack"`
	ID    store.StackID `json:"id"`
	Host  string        `json:"host,omitempty"`
	// Job is that of a job step, or the backup job reviewed, "" for a save of
	// the stack's data.
	Job       string `json:"job,omitempty"`
	OnFailure string `json:"on_failure"`

	State State `json:"state"`
	// Reason is a fixed word, and Words what the stack's page would say of it.
	Reason  string    `json:"reason,omitempty"`
	Words   string    `json:"words,omitempty"`
	Started time.Time `json:"started,omitzero"`
	Ended   time.Time `json:"ended,omitzero"`
	// RequestID names the stack's own record of the request: a deploy's, or that
	// of a queued request ("req_…").
	RequestID string `json:"request_id,omitempty"`
	// Changes is what the reviewed plan would do, by resource, without values.
	Changes []string `json:"changes,omitempty"`
	// Crashed is set on an update of a stack that had crashed.
	Crashed bool `json:"crashed,omitempty"`
	// Passed is set once the run has gone on from the item.
	Passed bool `json:"passed,omitempty"`
	// Retried is set once the item did not succeed and was tried again.
	Retried bool `json:"retried,omitempty"`
	// Reviewed is what the reviewed plan would do, in Brine's own form, to hold
	// a later plan against.
	Reviewed string `json:"reviewed,omitempty"`
}

// BacksUp reports whether the routine backs the stack up by itself: it has a
// schedule, and a Back up step with the stack or a job step with job, its backup
// job. identity tells the stack from a later one of its name, as Target's does.
func (r Routine) BacksUp(stack store.StackID, identity, job string) bool {
	return r.Schedule != nil && slices.ContainsFunc(r.Steps, func(step Step) bool {
		return slices.ContainsFunc(step.On, func(m Target) bool {
			return m.Stack == stack && m.Identity == identity && (step.Action == Backup || step.Action == Job && m.Job == job)
		})
	})
}

// View is a routine with its runs, newest first.
type View struct {
	Routine
	Runs []Run `json:"runs"`
}

// Active reports whether the run has not ended: Brine is working on it, or it
// asks.
func (r Run) Active() bool { return r.State == Planning || r.State == Running || r.State == Asking }

// CanContinue reports whether what is left of the run can be planned again: it
// did not get to its end, or something in it failed.
func (r Run) CanContinue() bool {
	return r.State == Failed || r.State == Stopped || r.State == Interrupted
}

// latest is the newest time written in the run, which is the last that Brine is
// known to have been at it.
func (r Run) latest() time.Time {
	at := r.At
	for _, it := range r.Items {
		for _, t := range []time.Time{it.Started, it.Ended} {
			if t.After(at) {
				at = t
			}
		}
	}
	return at
}

// short is an item that ended without doing what it was for.
func (i Item) short() bool {
	return i.State == Failed || i.State == Refused || i.State == Unknown || i.State == Waiting
}

// undone is an item that makes its run a failed one: it fell short, or was
// passed over when it was tried again after that.
func (i Item) undone() bool { return i.short() || i.Retried && i.State == Skipped }

// Settled is an item that lets the routine go on whatever its step says.
func (i Item) Settled() bool {
	return i.State == Succeeded || i.State == UpToDate || i.State == Skipped
}
