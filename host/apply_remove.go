package host

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/umayr/dill/internal/orchestrator"
)

// runRemoval is Apply of a stop or down. It takes the same locks as up, except
// the secrets lock: nothing here reads or writes a secret file.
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
	return a.finish(ctx, a.remove(ctx))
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
	for _, resource := range a.removal.intent.Resources {
		ids[resource.Name] = resource.ID
	}
	for _, job := range a.removal.jobs {
		ids[job.Name] = job.ID
	}
	for _, resource := range a.removal.intent.Resources {
		a.live = append(a.live, liveState{Name: resource.Name, Live: a.removal.lives[resource.ID]})
	}
	for _, change := range a.removal.plan.Changes {
		it := &item{res: ResourceResult{Resource: change.Resource, Verb: change.Verb, State: ResourceNotAttempted, ContainerID: ids[change.Resource.Name]}}
		a.items = append(a.items, it)
		a.byKey[key(change.Resource.Kind, change.Resource.Name)] = it
		if it.res.ContainerID != "" {
			a.known[it.res.ContainerID] = change.Resource.Name
		}
		if change.Verb == VerbNone {
			it.res.State = ResourceDone
		}
	}
}

// remove stops, and for down removes, each container by the ID that was
// reviewed. A container that failed keeps the ones it depends on.
func (a *applyRun) remove(ctx context.Context) error {
	r := a.req.Request
	order := a.removal.order
	var errs []error
	for _, resource := range a.removal.intent.Resources {
		it := a.byKey[key(Container, resource.Name)]
		if it.res.Verb == VerbNone {
			continue
		}
		if err := order.Check(resource.Service); err != nil {
			a.with(func() { it.res.Detail = err.Error() })
			errs = append(errs, err)
			continue
		}
		err := a.take(ctx, resource.Name, resource.ID, r.Action == Down, func(c context.Context) (bool, error) {
			return a.removal.intent.Revalidate(c, a.engine, resource)
		}, func(c context.Context) error {
			return a.engine.StopService(c, resource.ID)
		}, func(c context.Context) error { return a.engine.RemoveService(c, resource.ID) })
		if err != nil {
			order.KeepPrerequisites(resource.Service)
			errs = append(errs, err)
		}
		if a.halted() || ctx.Err() != nil {
			return errors.Join(errs...)
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	// There are jobs to remove only if the engine has them: jobContainers lists
	// none for one that does not.
	jobs, _ := a.engine.(orchestrator.JobEngine)
	for _, job := range a.removal.jobs {
		err := a.take(ctx, job.Name, job.ID, true, nil, func(c context.Context) error {
			return a.engine.StopService(c, job.ID)
		}, func(c context.Context) error { return jobs.RemoveJob(c, job.ID) })
		if err != nil {
			errs = append(errs, err)
		}
		if a.halted() || ctx.Err() != nil {
			return errors.Join(errs...)
		}
	}
	if err := a.dropNetwork(ctx); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// dropNetwork removes the stack's network after its containers, as dill down
// does. An engine that keeps it says so, and that is kept, not failed.
func (a *applyRun) dropNetwork(ctx context.Context) error {
	var it *item
	a.with(func() { it = a.byKey[key(Network, a.stack)] })
	if it == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var started error
	a.with(func() { started = a.start(it) })
	if started != nil {
		return started
	}
	c, cancel := detached(ctx, changeDeadline)
	defer cancel()
	err := a.engine.RemoveNetwork(c, a.stack)
	a.with(func() {
		switch {
		case err == nil:
			a.done(it)
		case answered(err) && strings.Contains(err.Error(), "retained"):
			it.res.State, it.res.Detail = ResourceKept, a.text(err)
			a.out.emit(EventResourceFinished, a.resource(it), it.res.Verb, "", it.res.Detail)
			a.save()
			err = nil
		case answered(err):
			a.fail(it, ReasonEngineError, err)
		default:
			a.unsure(it, ReasonEngineUnavailable, err)
		}
	})
	return err
}

// take stops a container by ID and, if remove, removes it. check says whether
// it is still the container that was reviewed. One that is gone already has
// what was asked of it. A step the engine did not answer ends the run: what it
// did is not known, so nothing else is changed.
func (a *applyRun) take(ctx context.Context, name, id string, remove bool, check func(context.Context) (bool, error), stop, rm func(context.Context) error) error {
	var it *item
	a.with(func() { it = a.byKey[key(Container, name)] })
	if err := ctx.Err(); err != nil {
		return err
	}
	if check != nil {
		c, cancel := context.WithTimeout(ctx, changeDeadline)
		ok, err := retried(a, c, func() (bool, error) { return check(c) })
		cancel()
		switch {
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
	if err := a.step(ctx, a.engine, id, "stop", stop); err != nil && !errors.Is(err, orchestrator.ErrNotFound) {
		a.halt()
		return err
	}
	if remove {
		if err := a.step(ctx, a.engine, id, "remove", rm); err != nil && !errors.Is(err, orchestrator.ErrNotFound) {
			a.halt()
			return err
		}
	}
	a.with(func() { a.done(it) })
	return nil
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
