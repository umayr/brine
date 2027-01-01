package host

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// runRemoval is Apply of a stop, down, rm or teardown. It takes the same locks
// as up, but the secrets lock only for a down of a recipe with jobs: its hooks
// run them, and they check the secret files as dill job does.
func (a *applyRun) runRemoval(ctx context.Context) (Result, error) {
	h, r := a.h, a.req.Request
	ev, err := h.evaluateRemoval(ctx, r)
	if err != nil {
		return a.finish(ctx, err)
	}
	a.ev = ev
	if applyHook != nil {
		applyHook("evaluated")
	}
	probe, err := h.connect(ctx)
	if err != nil {
		return a.finish(ctx, err)
	}
	engineID, daemonID, err := h.identifyDaemon(ctx, probe)
	if err == nil {
		err = h.markOn(ctx, probe) // as for up, before the stack's lock
	}
	probe.Close()
	if err != nil {
		return a.finish(ctx, err)
	}
	if err := a.pending.SetEngine(engineID); err != nil {
		return a.finish(ctx, journalError(err))
	}
	if err := a.pending.Lock(ctx); err != nil {
		return a.finish(ctx, journalError(err))
	}
	if err := a.holdQualified(ctx, daemonID); err != nil {
		return a.finish(ctx, err)
	}
	defer a.release()
	// A job that is asked reads its secrets as a hook's does. A broker's files
	// are never read, so such a job is a check that failed.
	asks := !r.AllowBrokerRemoval && a.stopReadsSecrets()
	if asks || r.Action == Down && ev.cfg != nil && len(ev.cfg.Jobs) > 0 {
		unlock, err := h.state.LockSecrets(a.stack)
		if err != nil {
			return a.finish(ctx, journalError(err))
		}
		defer unlock()
	}
	if applyHook != nil {
		applyHook("locked")
	}

	ctx, a.stop = context.WithCancel(ctx)
	defer a.stop()
	a.timeout = defaultTimeout
	engine, err := h.connect(ctx)
	if err != nil {
		return a.finish(ctx, err)
	}
	defer engine.Close()
	a.engine, a.engineID = engine, engineID
	var found *removing
	err = a.bounded(ctx, func(ctx context.Context) (err error) {
		found, err = h.observeRemoval(ctx, ev, engine, engineID)
		return err
	})
	if err != nil {
		return a.finish(ctx, err)
	}
	if found.plan.Digest != a.req.Digest {
		return a.finish(ctx, &Error{Reason: ReasonReviewChanged})
	}
	a.removal = found
	runs, err := a.holdRuns(ctx, found.plan, "")
	if err != nil {
		return a.finish(ctx, err)
	}
	if len(found.Before)+len(found.After) > 0 || asks && (r.Action == Stop || r.Action == Down || r.Action == Teardown) {
		// Only the hooks' jobs read the secret files, so only they need them: a
		// stack whose files are gone can still be taken down.
		if err := h.secretFiles(ctx, ev); err != nil {
			return a.finish(ctx, err)
		}
	}
	if err := a.ask(ctx, found.plan, ""); err != nil {
		return a.finish(ctx, err)
	}
	if applyHook != nil {
		applyHook("gated")
	}
	a.with(a.buildRemoval)
	if err := a.pending.Start(); err != nil {
		return a.finish(ctx, journalError(err))
	}
	a.with(func() {
		a.started = true
		a.readUntil = time.Now().Add(a.timeout)
	})
	a.out.emit(EventOperationStarted, nil, "", "", "")
	a.with(a.save)
	if applyHook != nil {
		applyHook("started")
	}
	if err := a.stopRuns(ctx, runs); err != nil {
		return a.finish(ctx, err)
	}
	found.Stopping = a.beforeStop
	err = found.Run(ctx, engine, a.wrap(engine), removalSteps{a})
	// No later Up may come to remove the tags of saves that are over.
	if err == nil {
		a.tidySnapshotImages(ctx, engine)
	}
	return a.finish(ctx, err)
}

// buildRemoval lists what the request does. a.mu is held.
func (a *applyRun) buildRemoval() {
	a.byKey = map[string]*item{}
	a.byService = map[string]*item{}
	a.known = map[string]string{}
	a.jobIDs = map[string]string{}
	a.created = map[string]bool{}
	if applyHook != nil {
		applyHook("build")
	}
	ids := map[string]string{}
	for _, resource := range a.removal.Intent.Resources {
		ids[resource.Name] = resource.ID
	}
	for _, job := range a.removal.Jobs {
		ids[job.Name] = job.ID
	}
	for _, resource := range a.removal.Intent.Resources {
		a.live = append(a.live, liveState{Name: resource.Name, Live: a.removal.Intent.Lives[resource.ID]})
	}
	for _, job := range jobChain(a.ev.cfg, append(slices.Clone(a.removal.Before), a.removal.After...)) {
		it := &item{res: ResourceResult{Resource: Resource{Kind: JobRun, Name: job}, Verb: VerbRun, State: ResourceNotAttempted}}
		a.items = append(a.items, it)
		a.byKey[key(JobRun, job)] = it
	}
	for _, change := range a.removal.plan.Changes {
		it := &item{res: ResourceResult{Resource: change.Resource, Verb: change.Verb, State: ResourceNotAttempted, ContainerID: ids[change.Resource.Name]}}
		a.items = append(a.items, it)
		a.byKey[key(change.Resource.Kind, change.Resource.Name)] = it
		if it.res.ContainerID != "" {
			a.known[it.res.ContainerID] = change.Resource.Name
		}
		switch {
		case change.Verb == VerbNone:
			it.res.State = ResourceDone
		case change.Verb == VerbKeep && change.Detail != "":
			it.res.State, it.res.Detail = ResourceKept, a.text(errors.New(change.Detail))
		case change.Verb == VerbKeep && change.Resource.Kind == Volume:
			it.res.State, it.res.Detail = ResourceKept, "the request does not delete data"
		case change.Verb == VerbKeep && change.Resource.Kind == Network:
			it.res.State, it.res.Detail = ResourceKept, "declared networks are never removed"
		case change.Verb == VerbKeep:
			it.res.State, it.res.Detail = ResourceKept, orchestrator.ErrRunning.Error()
		}
		if change.Resource.Kind == Image {
			for _, k := range a.removal.Tags {
				if k.Ref == change.Resource.Name {
					it.res.ImageID = k.ID
				}
			}
			for _, image := range a.removal.Images {
				if image.Name == change.Resource.Name {
					it.res.ImageID = image.ID
				}
			}
		}
	}
}

// removalSteps makes the changes of a removal as steps of the request.
type removalSteps struct{ a *applyRun }

func (s removalSteps) Container(ctx context.Context, c orchestrator.LeavingContainer) error {
	return s.a.take(ctx, c)
}

func (s removalSteps) Change(ctx context.Context, kind, name string, do func(context.Context) (string, error)) error {
	a := s.a
	var it *item
	var started error
	a.with(func() {
		it = a.byKey[key(ResourceKind(kind), name)]
		started = a.start(it)
	})
	if started != nil {
		return started
	}
	c, cancel := detached(ctx, changeDeadline)
	kept, err := do(c)
	cancel()
	a.with(func() {
		switch {
		case err == nil && kept != "":
			a.keep(it, errors.New(kept))
		case err == nil:
			a.done(it)
		case errors.Is(err, orchestrator.ErrOwnershipConflict):
			a.fail(it, ReasonOwnershipConflict, err)
		case ResourceKind(kind) == Image && answered(err):
			a.fail(it, ReasonEngineError, err)
		default:
			a.unsure(it, ReasonEngineUnavailable, err)
		}
	})
	a.halt()
	return err
}

func (s removalSteps) Hold(kind, name string, why error) {
	s.a.with(func() {
		it := s.a.byKey[key(ResourceKind(kind), name)]
		if it.res.Resource.Kind == Container {
			it.res.Detail = why.Error()
			return
		}
		s.a.keep(it, why)
	})
}

// cancelled is why a run that stops here stops, if a cancel is why. A run that
// stopped for a cancel has not succeeded.
func (a *applyRun) cancelled(ctx context.Context) error {
	if a.halted() {
		return nil
	}
	return ctx.Err()
}

// take stops and removes a container, as far as t says. One that is gone
// already has what was asked of it. A step the engine did not answer ends the
// run: what it did is not known, so nothing else is changed.
func (a *applyRun) take(ctx context.Context, t orchestrator.LeavingContainer) error {
	var it *item
	a.with(func() { it = a.byKey[key(Container, t.Name)] })
	if err := ctx.Err(); err != nil {
		return err
	}
	if t.Check != nil {
		c, cancel := context.WithTimeout(ctx, changeDeadline)
		ok, err := retried(a, c, func() (bool, error) { return t.Check(c) })
		cancel()
		switch {
		case errors.Is(err, orchestrator.ErrRunning):
			a.with(func() { a.keep(it, err) })
			return err
		case err != nil && errors.Is(err, orchestrator.ErrOwnershipConflict):
			a.with(func() {
				a.reason = ReasonOwnershipConflict
				a.fail(it, ReasonOwnershipConflict, err)
			})
			return err
		case err != nil:
			a.with(func() { a.unsure(it, ReasonEngineUnavailable, err) })
			a.halt()
			return err
		case !ok:
			a.with(func() { a.gone(it) })
			return nil
		}
	}
	// Containers are taken side by side, and after a step whose result is not
	// known none is made on another.
	if t.Stop != nil {
		if a.unsureOfAStep() {
			return orchestrator.ErrHalted
		}
		if err := a.step(ctx, a.engine, t.ID, "stop", t.Stop); err != nil && !errors.Is(err, orchestrator.ErrNotFound) {
			a.halt()
			return err
		}
	}
	if t.Remove != nil {
		if a.unsureOfAStep() {
			a.with(func() { a.fail(it, ReasonEngineError, orchestrator.ErrHalted) })
			return orchestrator.ErrHalted
		}
		if err := a.step(ctx, a.engine, t.ID, "remove", t.Remove); err != nil && !errors.Is(err, orchestrator.ErrNotFound) {
			a.halt()
			return err
		}
	}
	// A restart is not done when the container is stopped: it is when the
	// container is up again, which Run reports.
	if a.req.Request.Action != Restart {
		a.with(func() { a.done(it) })
	}
	return nil
}

// unsureOfAStep says whether the result of any step is not known. a.mu is not
// held.
func (a *applyRun) unsureOfAStep() bool {
	var unknown bool
	a.with(func() { unknown = a.unknown })
	return unknown
}

// gone notes a container that was not there when its turn came. a.mu is held.
func (a *applyRun) gone(it *item) {
	it.res.Detail = "already gone"
	a.removed(it, it.res.ContainerID, false)
	a.done(it)
}

// halt ends the run after a step whose result is not known. a.mu is not held.
func (a *applyRun) halt() {
	var unknown bool
	a.with(func() { unknown = a.unknown })
	if unknown && a.stop != nil {
		a.stop()
	}
}

// halted reports whether the run was ended by a step whose result is unknown
// or by a failure to save its record.
func (a *applyRun) halted() bool {
	var halted bool
	a.with(func() { halted = a.unknown || a.saveErr != nil })
	return halted
}
