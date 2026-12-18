package host

import (
	"context"
	"errors"

	"github.com/umayr/dill/core"
	"github.com/umayr/dill/internal/coordination"
	"github.com/umayr/dill/internal/dag"
)

// item is one resource of the result.
type item struct {
	res   ResourceResult
	begun bool // a step on it was started
}

func key(kind ResourceKind, name string) string { return string(kind) + "\x00" + name }

// build lists what the request does, from the plan as it stands after the
// pulls. It is called with a.mu held, before the journal says running.
func (a *applyRun) build() {
	a.byKey = map[string]*item{}
	a.byService = map[string]*item{}
	a.known = map[string]string{}
	a.jobIDs = map[string]string{}
	add := func(res Resource, verb Verb, state ResourceState) *item {
		it := &item{res: ResourceResult{Resource: res, Verb: verb, State: state}}
		a.items = append(a.items, it)
		if _, dup := a.byKey[key(res.Kind, res.Name)]; !dup {
			a.byKey[key(res.Kind, res.Name)] = it
		}
		return it
	}
	for _, change := range changes(a.ev.cfg, a.stack, a.final, observed{live: a.live, pulls: a.found.pulls, kept: a.found.kept}) {
		state := ResourceNotAttempted
		if change.Verb == VerbKeep {
			state = ResourceKept
		}
		it := add(change.Resource, change.Verb, state)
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
	for _, hook := range a.final.Hooks {
		if !hook.Manual && a.byKey[key(JobRun, hook.Job)] == nil {
			add(Resource{Kind: JobRun, Name: hook.Job}, VerbRun, ResourceNotAttempted)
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
}

// done notes that the resource has what was asked of it. a.mu is held.
func (a *applyRun) done(it *item) {
	if it == nil || it.res.State == ResourceDone || it.res.State == ResourceKept {
		return
	}
	a.begin(it)
	it.res.State = ResourceDone
	a.out.emit(EventResourceFinished, a.resource(it), it.res.Verb, "", "")
	a.save()
}

// fail notes the engine's answer to a step. a.mu is held.
func (a *applyRun) fail(it *item, reason Reason, err error) {
	if a.failure == nil {
		a.failure = err
	}
	if it == nil {
		return
	}
	a.begin(it)
	text := a.text(err)
	it.res.State, it.res.Reason, it.res.Detail = ResourceFailed, reason, text
	a.out.emit(EventResourceFailed, a.resource(it), it.res.Verb, reason, text)
	a.save()
}

// save writes the results so far. It does nothing before the request is
// running. A write that fails stops the run: the step in flight finishes, no
// other starts, and the outcome is unknown. a.mu is held.
func (a *applyRun) save() {
	if !a.started || a.saveErr != nil {
		return
	}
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
		out = append(out, coordination.RequestResource{
			Kind: string(r.Resource.Kind), Name: r.Resource.Name, Service: r.Resource.Service,
			Verb: string(r.Verb), State: string(r.State), Reason: string(r.Reason), Detail: r.Detail,
			ContainerID: r.ContainerID, ImageID: r.ImageID,
		})
	}
	return out
}

// progress is called by Deploy as a service moves. "ready" is the end of its
// work: a started container that never gets there did not succeed.
func (a *applyRun) progress(service, status string) {
	if status != "ready" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if it := a.byService[service]; it != nil {
		a.done(it)
	}
}

// finish records how the request ended and returns its result. err is what
// Deploy returned, or the reason a request was declined before it ran.
func (a *applyRun) finish(ctx context.Context, err error) (Result, error) {
	a.mu.Lock()
	started, saveErr := a.started, a.saveErr
	a.mu.Unlock()
	outcome, reason, text := a.conclude(ctx, err, started, saveErr)
	var records []coordination.RequestResource
	if started {
		a.mu.Lock()
		a.settle(err, outcome, reason, text)
		records = a.records()
		a.mu.Unlock()
	}
	a.out.emit(EventOperationFinished, nil, "", reason, text)
	rec, ferr := a.pending.Finish(string(outcome), string(reason), records, a.out.last())
	if ferr != nil {
		// The record stays as it was and is settled as interrupted: if the
		// request had started, its outcome is unknown there too.
		res := Result{RequestID: a.req.RequestID, Stack: a.stack, Action: Up, EngineID: a.engineID, Outcome: OutcomeUnknown, Reason: ReasonStateUnavailable}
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
	return res, &Error{Reason: reason, Detail: text}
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
	if !started {
		// Nothing was changed. Images may have been pulled.
		switch {
		case errors.As(err, &failure):
			return refusal(failure.Reason), failure.Reason, failure.Detail
		case errors.As(err, &panicked):
			return OutcomeDeclined, ReasonInternal, ""
		case errors.Is(err, core.ErrManualJobRequired):
			return OutcomeDeclined, ReasonJobRequired, a.text(err)
		}
		a.mu.Lock()
		pullFailed := false
		for _, pullErr := range a.pulled {
			pullFailed = pullFailed || pullErr != nil
		}
		a.mu.Unlock()
		if pullFailed && ctx.Err() == nil {
			return OutcomeDeclined, ReasonImageUnavailable, a.text(err)
		}
		var planned *Error
		if errors.As(planError(ctx, err, a.valuesOrNil()), &planned) {
			return refusal(planned.Reason), planned.Reason, planned.Detail
		}
		return OutcomeDeclined, ReasonInternal, ""
	}
	switch {
	case errors.As(err, &panicked):
		return OutcomeUnknown, ReasonInternal, ""
	case errors.As(err, &teardown):
		return OutcomeUnknown, ReasonEngineError, a.text(err)
	case ctx.Err() != nil && errors.Is(err, ctx.Err()):
		// Refined with cancellation.
		return OutcomeUnknown, contextError(ctx).(*Error).Reason, ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.jobFailed:
		return OutcomeFailed, ReasonJobFailed, a.text(err)
	case a.failure != nil:
		return OutcomeFailed, ReasonEngineError, a.text(err)
	case errors.Is(err, context.DeadlineExceeded):
		return OutcomeFailed, ReasonUnhealthy, a.text(err)
	}
	return OutcomeFailed, ReasonEngineError, a.text(err)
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
			case err == nil && outcome == OutcomeSucceeded:
				it.res.State = ResourceDone
			case it.begun && outcome == OutcomeUnknown:
				it.res.State, it.res.Reason, it.res.Detail = ResourceUnknown, reason, text
			case it.begun:
				it.res.State, it.res.Reason, it.res.Detail = ResourceFailed, reason, text
			}
		}
	}
}
