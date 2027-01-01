package host

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// item is one resource of the result.
type item struct {
	res     ResourceResult
	begun   bool   // a step on it was started
	started bool   // its container was created and started
	cut     bool   // and not waited for, because the run was over
	seen    string // a job container the cancel left, as the engine said it was
	check   bool   // a job that is a check
	exec    bool   // a job with runIn
	// grace is what a taken over container is given to stop.
	grace time.Duration
}

func key(kind ResourceKind, name string) string { return string(kind) + "\x00" + name }

// itemOf is the item of the container with this ID. A container that is taken
// over can have the name of the one made in its place. a.mu is held.
func (a *applyRun) itemOf(id string) *item {
	if it := a.takenItems[id]; it != nil {
		return it
	}
	return a.byKey[key(Container, a.known[id])]
}

// build lists what the request does, from the plan as it stands after the
// pulls. It is called with a.mu held, before the journal says running.
func (a *applyRun) build() {
	a.byKey = map[string]*item{}
	a.byService = map[string]*item{}
	a.known = map[string]string{}
	a.jobIDs = map[string]string{}
	a.created = map[string]bool{}
	if applyHook != nil {
		applyHook("build")
	}
	add := func(res Resource, verb Verb, state ResourceState) *item {
		it := &item{res: ResourceResult{Resource: res, Verb: verb, State: state}}
		a.items = append(a.items, it)
		if _, dup := a.byKey[key(res.Kind, res.Name)]; !dup {
			a.byKey[key(res.Kind, res.Name)] = it
		}
		return it
	}
	a.takenItems = map[string]*item{}
	for _, t := range a.ev.taken {
		it := &item{res: ResourceResult{Resource: Resource{Kind: Container, Name: t.Name, Service: t.Service}, Verb: VerbTakeOver,
			State: ResourceNotAttempted, ContainerID: t.ID}, grace: t.Stop}
		a.items = append(a.items, it)
		a.takenItems[t.ID], a.known[t.ID] = it, t.Name
	}
	for _, change := range changes(a.ev.cfg, a.stack, a.final, observed{live: a.live, pulls: a.found.pulls, makes: a.found.makes, kept: a.found.kept, ship: a.ev.ship.changes()}) {
		state := ResourceNotAttempted
		if change.Verb == VerbKeep {
			state = ResourceKept
		}
		it := add(change.Resource, change.Verb, state)
		if change.Verb == VerbKeep {
			// The record says it too, for a deploy nobody reviewed.
			it.res.Detail = change.Detail
		}
		if change.Resource.Kind == Container && change.Verb != VerbKeep && change.Resource.Service != "" {
			a.byService[change.Resource.Service] = it
		}
		if change.Resource.Kind == Image {
			if err, ok := a.pulled[change.Resource.Name]; ok {
				it.begun = true
				it.res.State = ResourceDone
				if err != nil {
					it.res.State, it.res.Reason, it.res.Detail = ResourceFailed, ReasonImageUnavailable, a.text(err)
				}
			}
		}
	}
	for _, step := range a.steps {
		if step.Action == SnapshotRestore {
			it := add(Resource{Kind: Snapshot, Name: step.SnapshotID, Service: step.Service}, VerbRestore, ResourceNotAttempted)
			a.byKey[restoreKey(step.Service)] = it
			continue
		}
		state, text := ResourceNotAttempted, ""
		switch step.Action {
		case SnapshotSkip:
			state, text = ResourceSkipped, cmp.Or(step.Detail, "skipped")
		case SnapshotNotNeeded:
			state, text = ResourceNotNeeded, step.Detail
		}
		add(Resource{Kind: Snapshot, Name: step.Service, Service: step.Service}, VerbSave, state).res.Detail = text
	}
	for _, hook := range a.final.Hooks {
		// Those of beforeStop and afterStart are added as they run, if at all.
		if !hook.Manual && hook.Phase != "beforeStop" && hook.Phase != "afterStart" && a.byKey[key(JobRun, hook.Job)] == nil {
			add(Resource{Kind: JobRun, Name: hook.Job}, VerbRun, ResourceNotAttempted).check = hook.Phase == "check"
		}
	}
	for _, live := range a.live {
		if live.Live != nil && live.Live.ID != "" {
			a.known[live.Live.ID] = live.Name
			if it := a.byKey[key(Container, live.Name)]; it != nil && it.res.ContainerID == "" {
				it.res.ContainerID, it.res.ImageID = live.Live.ID, live.Live.ImageID
			}
		}
	}
}

func (a *applyRun) resource(it *item) *Resource {
	r := it.res.Resource
	return &r
}

// begin notes that a step on the resource started. a.mu is held.
func (a *applyRun) begin(it *item) {
	if it == nil || it.begun {
		return
	}
	it.begun = true
	a.out.emit(EventResourceStarted, a.resource(it), it.res.Verb, "", "")
	// Written before the step: a process that is killed in it leaves this
	// record, and must not look as if the step never began.
	a.save()
}

// errNotJournaled stops a change that could not be recorded first.
var errNotJournaled = errors.New("the journal could not be written, so no change was made")

// start is begin for a step that is about to change the engine. The journal is
// written first, and if that fails, or the run was already stopped by a failed
// write, the step does not begin: the resource stays as it was and the caller
// makes no engine call. a.mu is held.
func (a *applyRun) start(it *item) error {
	fresh := it != nil && !it.begun
	if fresh {
		if kind := stepOf(it); kind != "" {
			a.did.enter(kind, it.res.Resource)
		}
	}
	a.begin(it)
	if a.saveErr == nil {
		return nil
	}
	if fresh {
		it.begun = false
		a.did.drop(it.res.Resource)
	}
	return errNotJournaled
}

// done notes that the resource has what was asked of it. a.mu is held.
func (a *applyRun) done(it *item) {
	// Only a resource that has no result yet gets one: a failed or unknown one
	// does not become done because a later step went well.
	if it == nil || it.res.State != ResourceNotAttempted {
		return
	}
	a.begin(it)
	it.res.State = ResourceDone
	a.did.leave(it.res.Resource, StepDone, "")
	a.out.emit(EventResourceFinished, a.resource(it), it.res.Verb, "", it.res.Detail)
	a.save()
}

// keep notes a resource the engine kept on purpose, with its reason: kept is
// not a failure. a.mu is held.
func (a *applyRun) keep(it *item, err error) {
	if it == nil || it.res.State != ResourceNotAttempted {
		return
	}
	a.begin(it)
	it.res.State, it.res.Detail = ResourceKept, a.text(err)
	a.did.drop(it.res.Resource)
	a.out.emit(EventResourceFinished, a.resource(it), it.res.Verb, "", it.res.Detail)
	a.save()
}

// checked notes how a check job ended. The calls to the engine for it say
// nothing of that: a check is stopped and looked at before it is told.
func (a *applyRun) checked(job string, how core.CheckResult, err error) {
	a.with(func() {
		it := a.byKey[key(JobRun, job)]
		// One whose container the engine may or may not have made is unknown.
		if it == nil || it.res.State == ResourceUnknown {
			return
		}
		switch how {
		case core.CheckPassed:
			a.done(it)
		case core.CheckFailed:
			a.jobFailed = true
			a.did.enter(StepCheck, it.res.Resource) // one that could not be run failed too
			a.fail(it, ReasonJobFailed, err)
		case core.CheckUnknown:
			a.unsure(it, ReasonJobFailed, err)
		case core.CheckStopped:
			// The request ends it and its step. One stopped because the time ran
			// out failed to pass, which is no engine that is away.
			a.checkLate = errors.Is(err, context.DeadlineExceeded)
		}
	})
}

// fail notes the engine's answer to a step. a.mu is held.
func (a *applyRun) fail(it *item, reason Reason, err error) {
	a.failAs(it, ResourceFailed, reason, err)
}

// failAs is fail for a step that may be left unknown while the outcome is not.
func (a *applyRun) failAs(it *item, state ResourceState, reason Reason, err error) {
	if a.failure == nil {
		a.failure = err
	}
	a.ended(it, state, reason, err)
}

func (a *applyRun) ended(it *item, state ResourceState, reason Reason, err error) {
	if it == nil {
		return
	}
	a.begin(it)
	text := a.text(err)
	it.res.State, it.res.Reason, it.res.Detail = state, reason, text
	how := StepFailed
	if state == ResourceUnknown {
		how = StepUnknown
	}
	a.did.leave(it.res.Resource, how, reason)
	a.out.emit(EventResourceFailed, a.resource(it), it.res.Verb, reason, text)
	a.save()
}

// unsure notes a step whose result the engine did not give, so that what it
// did is not known. The outcome of the request is then unknown. a.mu is held.
func (a *applyRun) unsure(it *item, reason Reason, err error) {
	if !a.unknown {
		// A job that did not fail is not job_failed: its result is not known.
		a.unknownReason = reason
		if reason == ReasonJobFailed {
			a.unknownReason = ReasonEngineUnavailable
		}
	}
	a.unknown = true
	a.ended(it, ResourceUnknown, reason, err)
}

// save writes the results so far. It does nothing before the request is
// running. A write that fails stops the run: the step in flight finishes, no
// other starts, and the outcome is unknown. a.mu is held.
func (a *applyRun) save() {
	if !a.started || a.saveErr != nil {
		return
	}
	a.pending.SetSteps(a.did.records())
	if err := a.pending.Update(a.records(), a.out.last()); err != nil {
		a.saveErr = err
		if a.stop != nil {
			a.stop()
		}
	}
}

func (a *applyRun) records() []coordination.RequestResource {
	out := make([]coordination.RequestResource, 0, len(a.items))
	for _, it := range a.items {
		r := it.res
		if it.begun && r.State == ResourceNotAttempted {
			// A step that began and has no result: if this is what the journal
			// keeps, the process ended in it and what it did is not known.
			r.State, r.Reason, r.Detail = ResourceUnknown, ReasonInterrupted, "the process ended while this step was running"
		}
		out = append(out, coordination.RequestResource{
			Kind: string(r.Resource.Kind), Name: r.Resource.Name, Service: r.Resource.Service,
			Verb: string(r.Verb), State: string(r.State), Reason: string(r.Reason), Detail: r.Detail,
			ContainerID: r.ContainerID, ImageID: r.ImageID, Stopped: r.Stopped, Restarted: r.Restarted,
		})
	}
	return out
}

// progress is called by Deploy as a service moves. "ready" is the end of its
// work: a started container that never gets there did not succeed.
func (a *applyRun) progress(service, status string) {
	a.with(func() {
		it := a.byService[service]
		switch {
		case it == nil:
		case status == "ready":
			a.done(it)
		case status == dag.Unchecked:
			it.cut = true
			a.did.leave(it.res.Resource, StepCancelled, "")
		}
	})
}

// finish records how the request ended and returns its result. err is what
// Deploy returned, or the reason a request was declined before it ran.
func (a *applyRun) finish(ctx context.Context, err error) (Result, error) {
	var started bool
	var saveErr error
	a.with(func() { started, saveErr = a.started, a.saveErr })
	if err != nil && ctx.Err() == nil {
		a.allOverdue(ctx)
	}
	outcome, reason, text := a.conclude(ctx, err, started, saveErr)
	// Starting a job never blocks its stack: the records of its runs say what
	// became of each, and no container is started that they do not name.
	if a.req.Request.Action == JobStart && outcome == OutcomeUnknown {
		outcome = OutcomeFailed
	}
	// Under the stack's lock, and before the request is recorded as succeeded.
	if outcome == OutcomeSucceeded {
		a.noteDeployedJobs(ctx)
	}
	a.with(func() {
		a.endSteps(restoredServices(err), outcome, reason)
		a.pending.SetSteps(a.did.records())
	})
	if started {
		a.h.written.keep(a.stack, a.req.RequestID, a.wrote)
	}
	var records []coordination.RequestResource
	if started {
		a.with(func() {
			a.settle(err, outcome, reason, text)
			records = a.records()
		})
	} else if len(a.failed) > 0 {
		// A declined record has no other place to say why, and a repeated
		// request ID is answered from it.
		for _, c := range a.failed {
			records = append(records, coordination.RequestResource{
				Kind: string(c.Resource.Kind), Name: c.Resource.Name, Service: c.Resource.Service,
				Verb: string(VerbNone), State: string(ResourceNotAttempted), Reason: string(reason), Detail: checkText(c),
			})
		}
	}
	a.out.emit(EventOperationFinished, nil, "", reason, text)
	if applyHook != nil {
		applyHook("finishing")
	}
	rec, ferr := a.pending.Finish(string(outcome), string(reason), records, a.out.last())
	if ferr != nil {
		// The record stays as it was and is settled as interrupted: if the
		// request had started, its outcome is unknown there too.
		res := Result{RequestID: a.req.RequestID, Stack: a.stack, Action: a.req.Request.Action, EngineID: a.engineID, Outcome: OutcomeUnknown, Reason: ReasonStateUnavailable}
		if res.Action == JobStart {
			res.Outcome = OutcomeFailed // as it will be settled
		}
		if !started {
			res.Outcome = OutcomeDeclined
		}
		return res, &Error{Reason: ReasonStateUnavailable}
	}
	res, rerr := result(rec, nil)
	if rerr != nil {
		return res, rerr
	}
	if outcome == OutcomeSucceeded {
		return res, nil
	}
	// A refusal keeps what it says: the blocking request, the files, the
	// diagnostics.
	var refusal *Error
	if errors.As(err, &refusal) && refusal.Reason == reason {
		return res, refusal
	}
	answer := &Error{Reason: reason, Detail: text, Job: core.ManualJob(err)}
	var lacking *orchestrator.CapabilityError
	if !started && errors.As(err, &lacking) {
		answer.Checks = capabilityChecks(lacking, a.valuesOrNil())
	}
	return res, answer
}

// conclude gives the outcome of Deploy's error.
func (a *applyRun) conclude(ctx context.Context, err error, started bool, saveErr error) (Outcome, Reason, string) {
	if saveErr != nil {
		return OutcomeUnknown, ReasonStateUnavailable, ""
	}
	if err == nil {
		return OutcomeSucceeded, "", ""
	}
	var failure *Error
	var panicked *dag.PanicError
	var teardown *core.TeardownError
	var incomplete *core.RollbackError
	if !started {
		// Nothing was changed. Images may have been pulled.
		switch {
		case errors.As(err, &failure):
			return refusal(failure.Reason), failure.Reason, failure.Detail
		case errors.As(err, &panicked):
			return OutcomeDeclined, ReasonInternal, ""
		case errors.As(err, new(*core.SnapshotError)):
			return OutcomeDeclined, ReasonSnapshotFailed, a.text(err)
		case errors.Is(err, core.ErrManualJobRequired):
			return OutcomeDeclined, ReasonJobRequired, a.text(err)
		}
		pullFailed := false
		a.with(func() {
			for _, pullErr := range a.pulled {
				pullFailed = pullFailed || pullErr != nil
			}
		})
		if pullFailed && ctx.Err() == nil {
			return OutcomeDeclined, ReasonImageUnavailable, a.text(err)
		}
		if planned, ok := errors.AsType[*Error](planError(ctx, err, a.valuesOrNil())); ok {
			return refusal(planned.Reason), planned.Reason, planned.Detail
		}
		return OutcomeDeclined, ReasonInternal, ""
	}
	switch {
	case errors.As(err, &panicked):
		return OutcomeUnknown, ReasonInternal, ""
	case errors.As(err, &teardown), errors.As(err, &incomplete):
		return OutcomeUnknown, ReasonEngineError, a.text(err)
	}
	var outcome Outcome
	var reason Reason
	a.with(func() {
		outcome, reason = OutcomeFailed, ReasonEngineError
		switch {
		case a.unknown:
			// A step's result is not known: not job_failed, not unhealthy.
			outcome, reason = OutcomeUnknown, cmp.Or(a.unknownReason, ReasonEngineError)
		case a.reason != "":
			reason = a.reason
		case (errors.As(err, new(*core.SnapshotError)) || errors.Is(err, orchestrator.ErrSnapshotRunning)) && ctx.Err() == nil:
			reason = ReasonSnapshotFailed
		case a.jobFailed || (a.checkLate || errors.As(err, new(*core.HookError))) && ctx.Err() == nil:
			reason = ReasonJobFailed
		case a.failure != nil:
		case ctx.Err() != nil:
			// Cancelled with every started step known. A change that was
			// started has been seen through, none was started after.
			outcome, reason = OutcomeCancelled, contextError(ctx).(*Error).Reason
		case len(a.ev.taken) > 0 && errors.Is(err, context.DeadlineExceeded):
			// The new containers were not ready in time and the old ones are
			// back, with every step known. transport would read the deadline
			// as the engine being away.
			reason = ReasonUnhealthy
		case transport(err):
			// The engine stopped answering and did not come back in time.
			outcome, reason = OutcomeUnknown, ReasonEngineUnavailable
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, orchestrator.ErrConditionFailed):
			// The wait ran out, or the engine itself calls the container unhealthy.
			reason = ReasonUnhealthy
		}
	})
	return outcome, reason, a.text(err)
}

// refusal is how a request ended that changed nothing.
func refusal(reason Reason) Outcome {
	if reason == ReasonCancelled || reason == ReasonTimeout {
		return OutcomeCancelled
	}
	return OutcomeDeclined
}

func (a *applyRun) valuesOrNil() []string {
	if a.ev == nil {
		return nil
	}
	return a.ev.values
}

// settle gives every resource its final state. a.mu is held.
func (a *applyRun) settle(err error, outcome Outcome, reason Reason, text string) {
	for _, it := range a.items {
		switch it.res.State {
		case ResourceNotAttempted:
			switch {
			case err == nil && outcome == OutcomeSucceeded && it.res.Resource.Kind == Snapshot:
				// A save that never ran did not have to: it is not done.
				it.res.State, it.res.Detail = ResourceNotNeeded, notNeeded
			case err == nil && outcome == OutcomeSucceeded:
				it.res.State = ResourceDone
			case it.begun && outcome == OutcomeUnknown:
				it.res.State, it.res.Reason, it.res.Detail = ResourceUnknown, reason, text
			case it.begun && outcome == OutcomeCancelled:
				it.res.State, it.res.Reason, it.res.Detail = ResourceFailed, reason, "cancelled before it finished"
				if it.started {
					it.res.Detail = dag.Unchecked
				}
				if it.seen != "" {
					it.res.Detail = "started, not waited for; the container is " + it.seen
				}
			case it.begun && it.cut:
				// It is not why the request failed.
				it.res.State, it.res.Detail = ResourceFailed, dag.Unchecked
			case it.begun:
				it.res.State, it.res.Reason, it.res.Detail = ResourceFailed, reason, text
			}
		}
	}
	a.restored(restoredServices(err), text)
	a.settleTaken(restoredServices(err), outcome)
	for _, it := range a.items {
		res := it.res.Resource
		if note := a.notes[res.Service]; note != "" && res.Kind == Container && it.res.Detail == "" &&
			it.res.Verb != VerbRemove && it.res.Verb != VerbKeep {
			it.res.Detail = note
		}
	}
}

// settleTaken says where each container that was to be taken over is. a.mu is
// held.
func (a *applyRun) settleTaken(back []string, outcome Outcome) {
	for id, it := range a.takenItems {
		now := a.where[id]
		if now == "" {
			now = "what became of it is not known: look for " + it.res.Resource.Name + " and " + orchestrator.TakenName(it.res.Resource.Name)
		}
		switch {
		case outcome == OutcomeSucceeded:
			it.res.Detail = "stopped and kept as " + orchestrator.TakenName(it.res.Resource.Name)
		case slices.Contains(back, it.res.Resource.Service) && it.begun:
			it.res.State, it.res.Reason = ResourceRestored, ""
			it.res.Detail = "the old container is back: " + now
		case it.begun:
			it.res.Detail = now
		}
	}
}

// restoredServices are those whose previous containers a failed update put
// back, all of them or some.
func restoredServices(err error) []string {
	var back *core.RolledBackError
	var incomplete *core.RollbackError
	switch {
	case errors.As(err, &back):
		return back.Services
	case errors.As(err, &incomplete):
		return incomplete.Restored
	}
	return nil
}

// restored notes the services whose previous containers are back. What was
// recorded of the replacements is about containers that are gone. a.mu is held.
func (a *applyRun) restored(services []string, text string) {
	for _, service := range services {
		it := a.byService[service]
		// What was made for a container that was taken over is only gone.
		if it == nil || a.ev.takes(service) {
			continue
		}
		it.res.State, it.res.Reason = ResourceRestored, ""
		it.res.Detail = detail("the previous container is back: "+text, a.valuesOrNil())
		for _, live := range a.live {
			if live.Name == it.res.Resource.Name && live.Live != nil {
				it.res.ContainerID, it.res.ImageID = live.Live.ID, live.Live.ImageID
			}
		}
	}
}
