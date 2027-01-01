package host

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// StepKind is what a request does in a [Step].
type StepKind string

const (
	StepChecking   StepKind = "checking"   // everything before the first change but the pulls
	StepPulling    StepKind = "pulling"    // an image
	StepSaving     StepKind = "saving"     // a service's data
	StepRestoring  StepKind = "restoring"  // a service's data, from a snapshot
	StepJob        StepKind = "job"        // running a job, or a one-shot service to its end
	StepExec       StepKind = "exec"       // running a job with runIn, a command in a service
	StepReplacing  StepKind = "replacing"  // from stopping the old container to starting the new
	StepStarting   StepKind = "starting"   // a container that was not running
	StepRestarting StepKind = "restarting" // stopping a container and starting it again
	StepStopping   StepKind = "stopping"
	StepRemoving   StepKind = "removing"
	StepWaiting    StepKind = "waiting" // for a started container to stay up
	StepHealth     StepKind = "health"  // for a started container to be healthy
	// StepCheck is running a check job, once every service is ready.
	StepCheck StepKind = "check"
	// StepReturning is putting back the container that was replaced.
	StepReturning StepKind = "returning"
)

// StepState is how far a [Step] is.
type StepState string

const (
	StepRunning   StepState = "running"
	StepDone      StepState = "done"
	StepFailed    StepState = "failed"
	StepCancelled StepState = "cancelled" // given up because the request was over
	StepUnknown   StepState = "unknown"   // Dill cannot tell how it ended
)

// Step is one thing a request did or is doing. Only what happened has one.
type Step struct {
	Kind     StepKind
	Resource Resource // empty for StepChecking
	State    StepState
	Start    time.Time
	End      time.Time // zero while it runs, and when it is not known
	// Cause is why a failed step failed, and ExitCode what its container ended
	// with, when it ended.
	Cause    Reason
	ExitCode *int
}

// steps are those of one request. A resource is in one step at a time.
type steps struct {
	all  []Step
	open map[string]int // the resource's key to its step in all
}

func (s *steps) in(res Resource) StepKind {
	if i, ok := s.open[key(res.Kind, res.Name)]; ok {
		return s.all[i].Kind
	}
	return ""
}

// enter notes that a step began, and reports whether it is a new one. A step
// that the resource was still in did not get where it was going.
func (s *steps) enter(kind StepKind, res Resource) bool {
	if s.in(res) == kind {
		return false
	}
	s.leave(res, StepFailed, "")
	if kind != StepPulling {
		s.leave(Resource{}, StepDone, "")
	}
	if s.open == nil {
		s.open = map[string]int{}
	}
	s.open[key(res.Kind, res.Name)] = len(s.all)
	s.all = append(s.all, Step{Kind: kind, Resource: res, State: StepRunning, Start: stepTime()})
	return true
}

// why notes why the step that the resource is in fails.
func (s *steps) why(res Resource, cause Reason, exitCode *int) {
	if i, ok := s.open[key(res.Kind, res.Name)]; ok {
		s.all[i].Cause, s.all[i].ExitCode = cause, exitCode
	}
}

// leave ends the step that the resource is in, if it is in one.
func (s *steps) leave(res Resource, state StepState, cause Reason) {
	k := key(res.Kind, res.Name)
	i, ok := s.open[k]
	if !ok {
		return
	}
	delete(s.open, k)
	step := &s.all[i]
	step.State, step.End = state, stepTime()
	if state == StepFailed || state == StepUnknown {
		step.Cause = cmp.Or(step.Cause, cause)
	}
}

// drop forgets the step that the resource is in: nothing was done.
func (s *steps) drop(res Resource) {
	k := key(res.Kind, res.Name)
	if i, ok := s.open[k]; ok {
		delete(s.open, k)
		s.all[i].Kind = ""
	}
}

func (s *steps) list(running bool) []Step {
	return ordered(slices.DeleteFunc(slices.Clone(s.all), func(step Step) bool { return step.Kind == "" }), running)
}

// ordered has what ended first and what runs last, so that the present step is
// the last one. One left open by a request that is over has no known end.
func ordered(all []Step, running bool) []Step {
	for i := range all {
		if !running && all[i].State == StepRunning {
			all[i].State = StepUnknown
		}
	}
	slices.SortStableFunc(all, func(a, b Step) int {
		if a.End.IsZero() != b.End.IsZero() {
			if a.End.IsZero() {
				return 1
			}
			return -1
		}
		return cmp.Or(a.End.Compare(b.End), a.Start.Compare(b.Start))
	})
	return all
}

func stepTime() time.Time { return time.Now().UTC().Round(time.Millisecond) }

func (s *steps) records() []coordination.RequestStep {
	var out []coordination.RequestStep
	for _, step := range s.list(true) {
		out = append(out, coordination.RequestStep{Kind: string(step.Kind), Resource: string(step.Resource.Kind), Name: step.Resource.Name, Service: step.Resource.Service,
			State: string(step.State), Start: step.Start, End: step.End, Cause: string(step.Cause), ExitCode: step.ExitCode})
	}
	return out
}

func recordedSteps(records []coordination.RequestStep, running bool) []Step {
	var out []Step
	for _, r := range records {
		out = append(out, Step{Kind: StepKind(r.Kind), Resource: Resource{Kind: ResourceKind(r.Resource), Name: r.Name, Service: r.Service},
			State: StepState(r.State), Start: r.Start, End: r.End, Cause: Reason(r.Cause), ExitCode: r.ExitCode})
	}
	return ordered(out, running)
}

// stepOf is the step that acting on an item is, or "" for one too short to
// name, such as making a network.
func stepOf(it *item) StepKind {
	switch verb := it.res.Verb; it.res.Resource.Kind {
	case JobRun:
		switch {
		case verb == VerbRun && it.exec:
			return StepExec
		case verb == VerbRun && it.check:
			return StepCheck
		case verb == VerbRun:
			return StepJob
		}
	case Snapshot:
		switch verb {
		case VerbSave:
			return StepSaving
		case VerbRestore:
			return StepRestoring
		}
	case Container:
		switch verb {
		case VerbCreate, VerbStart:
			return StepStarting
		case VerbRecreate:
			return StepReplacing
		case VerbRestart:
			return StepRestarting
		case VerbStop, VerbTakeOver:
			return StepStopping
		case VerbRestore:
			return StepReturning
		}
	}
	switch it.res.Resource.Kind {
	case Container, Volume, Snapshot, JobRun:
		if it.res.Verb == VerbRemove {
			return StepRemoving
		}
	}
	return ""
}

// undoing is the step that a change to a container is when it undoes what the
// request did, or "". mine says that the request created the container.
func undoing(it *item, what string, mine bool) StepKind {
	switch {
	case it == nil:
	case it.res.Verb == VerbRecreate && (mine || what == "start"), what == "put back", it.res.Verb == VerbTakeOver && what == "start":
		return StepReturning
	case mine:
		return StepRemoving
	}
	return ""
}

// waited notes what the engine said of a container that is waited for. One that
// was up at once was not waited for, but that a changed one is healthy is said.
func (a *applyRun) waited(ctx context.Context, inner orchestrator.Engine, id string, health, ready bool, err error) {
	if err != nil && ctx.Err() != nil {
		return // the wait is over, which says nothing of the container
	}
	kind, cause := StepWaiting, ReasonExited
	if health {
		kind, cause = StepHealth, ReasonUnhealthy
	}
	var it *item
	a.with(func() {
		if it = a.itemOf(id); it == nil {
			return
		}
		now := a.did.in(it.res.Resource)
		if now == StepReturning {
			kind = now
		}
		healthy := ready && kind == StepHealth && it.res.Verb != VerbNone
		if (!ready || healthy) && a.did.enter(kind, it.res.Resource) {
			a.out.emit(EventResourceWaiting, a.resource(it), it.res.Verb, "", "")
		}
		if ready && (now == kind || healthy) {
			a.did.leave(it.res.Resource, StepDone, "")
			if kind == StepReturning {
				a.out.emit(EventResourceFinished, a.resource(it), VerbRestore, "", "")
			}
		}
	})
	if it == nil || err == nil {
		return
	}
	state := StepFailed
	if !errors.Is(err, orchestrator.ErrConditionFailed) {
		state, cause = StepUnknown, ReasonEngineUnavailable
	} else if kind != StepReturning {
		a.lastWords(ctx, inner, id, cause)
	}
	a.with(func() { a.did.leave(it.res.Resource, state, cause) })
}

// overdue ends the wait for a container that was not ready in time, before it
// is removed or the request ends.
func (a *applyRun) overdue(ctx context.Context, engine orchestrator.Engine, id string) {
	var it *item
	a.with(func() {
		if found := a.itemOf(id); found != nil {
			if now := a.did.in(found.res.Resource); now == StepWaiting || now == StepHealth {
				it = found
			}
		}
	})
	if it != nil {
		a.lastWords(ctx, engine, id, ReasonTimeout)
		a.with(func() { a.did.leave(it.res.Resource, StepFailed, ReasonTimeout) })
	}
}

// endSteps ends what the request was still in when it ended. a.mu is held.
func (a *applyRun) endSteps(back []string, outcome Outcome, reason Reason) {
	state := map[Outcome]StepState{OutcomeSucceeded: StepDone, OutcomeUnknown: StepUnknown, OutcomeCancelled: StepCancelled}[outcome]
	state = cmp.Or(state, StepFailed)
	for _, i := range a.did.open {
		step := a.did.all[i]
		switch {
		case step.Kind != StepReturning:
			a.did.leave(step.Resource, state, reason)
		case slices.Contains(back, step.Resource.Service):
			a.did.leave(step.Resource, StepDone, "")
		default:
			// Whether it is back is not known.
			a.did.leave(step.Resource, StepUnknown, reason)
		}
	}
}
