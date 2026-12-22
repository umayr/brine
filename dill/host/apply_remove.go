package host

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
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
	if r.Action == Down && ev.cfg != nil && len(ev.cfg.Jobs) > 0 {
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
	if len(found.before)+len(found.after) > 0 {
		// Only the hooks' jobs read the secret files, so only they need them: a
		// stack whose files are gone can still be taken down.
		if a.files, err = h.secretFiles(ctx, ev); err != nil {
			return a.finish(ctx, err)
		}
		ctx = config.WithSecretFiles(ctx, a.files)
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
	return a.finish(ctx, a.removeWithHooks(ctx))
}

// removeWithHooks runs the beforeDown jobs, which can stop the removal, then
// removes, and then, if that went well, the afterDown jobs.
func (a *applyRun) removeWithHooks(ctx context.Context) error {
	if len(a.removal.before)+len(a.removal.after) == 0 {
		return a.remove(ctx)
	}
	engine := a.wrap(a.engine)
	after, err := core.PrepareDownHooks(ctx, engine, a.removal.intent, a.ev.cfg)
	if err != nil {
		return err
	}
	if err := a.remove(ctx); err != nil {
		return err
	}
	if after != nil {
		return after()
	}
	return nil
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
	for _, job := range jobChain(a.ev.cfg, append(slices.Clone(a.removal.before), a.removal.after...)) {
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
			it.res.State, it.res.Detail = ResourceKept, "running, so rm leaves it"
		}
		if change.Resource.Kind == Image {
			for _, k := range a.removal.tags {
				if k.Ref == change.Resource.Name {
					it.res.ImageID = k.ID
				}
			}
			for _, image := range a.removal.images {
				if image.Name == change.Resource.Name {
					it.res.ImageID = image.ID
				}
			}
		}
	}
}

// remove acts on each container by the ID that was reviewed: stop stops it,
// down and teardown stop and remove it, and rm removes it if it is not running.
// A container that failed, or that rm leaves, keeps the ones it depends on.
func (a *applyRun) remove(ctx context.Context) error {
	// A volume not reached is kept: something before it did not go as reviewed.
	defer a.holdVolumes()
	r := a.req.Request
	order := a.removal.order
	var errs []error
	for _, resource := range a.removal.intent.Resources {
		it := a.byKey[key(Container, resource.Name)]
		if it.res.Verb == VerbNone {
			continue
		}
		if it.res.Verb == VerbKeep {
			order.KeepPrerequisites(resource.Service)
			continue
		}
		if err := order.Check(resource.Service); err != nil {
			a.with(func() { it.res.Detail = err.Error() })
			errs = append(errs, err)
			continue
		}
		err := a.take(ctx, resource.Name, resource.ID, r.Action != Remove, r.Action != Stop, func(c context.Context) (bool, error) {
			return a.removal.intent.Revalidate(c, a.engine, resource)
		}, func(c context.Context) error {
			return a.engine.StopService(c, resource.ID)
		}, func(c context.Context) error { return a.engine.RemoveService(c, resource.ID) })
		if err != nil {
			order.KeepPrerequisites(resource.Service)
			errs = append(errs, err)
		}
		if a.halted() || ctx.Err() != nil {
			return errors.Join(append(errs, a.cancelled(ctx))...)
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	// There are jobs to remove only if the engine has them: jobContainers lists
	// none for one that does not.
	jobs, _ := a.engine.(orchestrator.JobEngine)
	for _, job := range a.removal.jobs {
		if a.byKey[key(Container, job.Name)].res.Verb == VerbKeep {
			continue
		}
		err := a.take(ctx, job.Name, job.ID, r.Action != Remove, true, nil, func(c context.Context) error {
			return a.engine.StopService(c, job.ID)
		}, func(c context.Context) error { return jobs.RemoveJob(c, job.ID) })
		if err != nil {
			errs = append(errs, err)
		}
		if a.halted() || ctx.Err() != nil {
			return errors.Join(append(errs, a.cancelled(ctx))...)
		}
	}
	// Volumes go only once every container has.
	gone := len(errs) == 0
	if err := a.dropNetwork(ctx); err != nil {
		errs = append(errs, err)
	}
	errs = append(errs, a.dropOwned(ctx, gone))
	if errors.Join(errs...) == nil && !a.halted() {
		errs = append(errs, a.dropImages(ctx))
	}
	return errors.Join(errs...)
}

// dropImages removes the images a teardown reviewed, after its containers. An
// image whose tag points elsewhere now is not the one that was reviewed, and
// stays. One that other containers use is refused by the engine unless the
// request forces it.
func (a *applyRun) dropImages(ctx context.Context) error {
	var errs []error
	for _, k := range a.removal.tags {
		if ctx.Err() != nil || a.halted() {
			errs = append(errs, a.cancelled(ctx))
			break
		}
		var it *item
		var started error
		a.with(func() {
			it = a.byKey[key(Image, k.Ref)]
			started = a.start(it)
		})
		if started != nil {
			return started
		}
		c, cancel := detached(ctx, changeDeadline)
		// By name and never forced, so no other name and no container goes.
		err := a.engine.RemoveImage(c, k.Ref, false)
		cancel()
		a.with(func() {
			switch {
			case err == nil:
				a.done(it)
			case answered(err) && errors.Is(err, orchestrator.ErrImageKept):
				a.keep(it, err)
				err = nil
			case answered(err):
				a.fail(it, ReasonEngineError, err)
			default:
				a.unsure(it, ReasonEngineUnavailable, err)
			}
		})
		if err != nil {
			errs = append(errs, err)
		}
	}
	for _, image := range a.removal.images {
		if ctx.Err() != nil || a.halted() {
			errs = append(errs, a.cancelled(ctx))
			break
		}
		var it *item
		var started error
		a.with(func() {
			it = a.byKey[key(Image, image.Name)]
			started = a.start(it)
		})
		if started != nil {
			return started
		}
		c, cancel := detached(ctx, changeDeadline)
		current, err := a.engine.LocalImageID(c, image.Name)
		// A tag that is gone is as changed as one that moved: the image may
		// be known by a name nobody reviewed.
		changed := err == nil && current != image.ID
		if err == nil && !changed {
			err = a.removeImage(c, image)
		}
		cancel()
		a.with(func() {
			switch {
			case changed:
				err = fmt.Errorf("the tag of %s no longer names the reviewed image; retained", image.Name)
				a.fail(it, ReasonOwnershipConflict, err)
			case err == nil:
				a.done(it)
			case answered(err) && errors.Is(err, orchestrator.ErrImageKept):
				// Another stack's container, or another tag, still needs it:
				// the engine keeps it, as it keeps a network, and the
				// teardown has done what it can.
				a.keep(it, err)
				err = nil
			case answered(err):
				a.fail(it, ReasonEngineError, err)
			default:
				a.unsure(it, ReasonEngineUnavailable, err)
			}
		})
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// removeImage removes one reviewed image. A forced request removes the tag the
// recipe names, so no other name of the image goes, and the engine refuses it
// while any container uses the image; it never removes a container or a tag of
// another stack.
func (a *applyRun) removeImage(ctx context.Context, image imageRef) error {
	if a.req.Request.ForceImageRemoval {
		return a.engine.RemoveImage(ctx, image.Name, true)
	}
	if keeper, ok := a.engine.(orchestrator.ImageKeeper); ok {
		held, err := orchestrator.HeldBySnapshot(ctx, keeper, image.ID)
		if err != nil {
			return err
		}
		if held {
			return a.engine.RemoveImage(ctx, image.Name, true)
		}
	}
	return a.engine.RemoveImage(ctx, image.ID, false)
}

// dropNetwork removes the stack's network after its containers, as dill down
// does. An engine that keeps it says so, and that is kept, not failed.
func (a *applyRun) dropNetwork(ctx context.Context) error {
	var it *item
	a.with(func() { it = a.byKey[key(Network, a.stack)] })
	// dropOwned removes a teardown's.
	if it == nil || a.removal.owned != nil {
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
			a.keep(it, err)
			err = nil
		case answered(err):
			a.fail(it, ReasonEngineError, err)
		default:
			a.unsure(it, ReasonEngineUnavailable, err)
		}
	})
	return err
}

// errVolumeKept fails a teardown that did not delete a volume it reviewed for
// deletion.
var errVolumeKept = errors.New("a volume that was to be deleted is still there")

// dropOwned removes the networks and volumes a teardown reviewed, each only if
// it is still what was reviewed and nothing uses it. Without gone a container
// of the stack is left, and no volume is touched.
func (a *applyRun) dropOwned(ctx context.Context, gone bool) error {
	var errs []error
	for _, o := range a.removal.owned {
		volume := o.Kind == string(Volume)
		if o.Keep != "" || volume && !gone {
			continue
		}
		if ctx.Err() != nil || a.halted() {
			errs = append(errs, a.cancelled(ctx))
			break
		}
		var it *item
		var started error
		a.with(func() {
			it = a.byKey[key(ResourceKind(o.Kind), o.Name)]
			started = a.start(it)
		})
		if started != nil {
			return started
		}
		c, cancel := detached(ctx, changeDeadline)
		kept, err := o.Remove(c, a.engine, a.removal.scope)
		cancel()
		a.with(func() {
			switch {
			case err != nil:
				a.unsure(it, ReasonEngineUnavailable, err)
				errs = append(errs, err)
			case kept != "":
				a.keep(it, errors.New(kept))
				if volume {
					errs = append(errs, errVolumeKept)
				}
			default:
				a.done(it)
			}
		})
		a.halt()
	}
	return errors.Join(errs...)
}

// cancelled is why a run that stops here stops, if a cancel is why. A run that
// stopped for a cancel has not succeeded.
func (a *applyRun) cancelled(ctx context.Context) error {
	if a.halted() {
		return nil
	}
	return ctx.Err()
}

// holdVolumes reports every volume that was to be deleted and was not reached.
func (a *applyRun) holdVolumes() {
	a.with(func() {
		for _, it := range a.items {
			if it.res.Resource.Kind == Volume && it.res.Verb == VerbRemove && it.res.State == ResourceNotAttempted {
				a.keep(it, errors.New("not attempted: an earlier step did not finish"))
			}
		}
	})
}

// take stops a container by ID if stopFirst and, if remove, removes it. check says whether
// it is still the container that was reviewed. One that is gone already has
// what was asked of it. A step the engine did not answer ends the run: what it
// did is not known, so nothing else is changed.
func (a *applyRun) take(ctx context.Context, name, id string, stopFirst, remove bool, check func(context.Context) (bool, error), stop, rm func(context.Context) error) error {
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
	if stopFirst {
		if err := a.step(ctx, a.engine, id, "stop", stop); err != nil && !errors.Is(err, orchestrator.ErrNotFound) {
			a.halt()
			return err
		}
	}
	if remove {
		if err := a.step(ctx, a.engine, id, "remove", rm); err != nil && !errors.Is(err, orchestrator.ErrNotFound) {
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
