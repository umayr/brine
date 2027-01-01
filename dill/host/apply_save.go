package host

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// runSave is Apply of a save. It takes the locks up takes, and changes no
// container but to stop and start those it saves.
func (a *applyRun) runSave(ctx context.Context) (Result, error) {
	h, r := a.h, a.req.Request
	ev, err := h.evaluateSave(ctx, r)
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
	unlock, err := h.state.LockSecrets(a.stack)
	if err != nil {
		return a.finish(ctx, journalError(err))
	}
	defer unlock()
	if applyHook != nil {
		applyHook("locked")
	}
	if err := h.secretFiles(ctx, ev); err != nil {
		return a.finish(ctx, err)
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

	saver := core.NewDataSaver(engine, ev.cfg, a.stack, a.req.RequestID, &snapshotRecords{a: a})
	found, err := a.readySave(ctx, saver)
	if err != nil {
		return a.finish(ctx, err)
	}
	a.removals = found.plan.Removals
	a.with(func() { a.buildSave(found) })
	if err := a.pending.Start(); err != nil {
		return a.finish(ctx, journalError(err))
	}
	a.with(func() { a.started = true })
	a.out.emit(EventOperationStarted, nil, "", "", "")
	a.with(a.save)
	if applyHook != nil {
		applyHook("started")
	}
	if err := a.stopRuns(ctx, found.stop); err != nil {
		return a.finish(ctx, err)
	}
	// All of them before the first service is stopped.
	if err := a.beforeStop(ctx); err != nil {
		return a.finish(ctx, err)
	}
	err = a.saveEach(ctx, saver, found)
	a.tidySaved(ctx, engine, err)
	return a.finish(ctx, err)
}

// readySave is everything before the first change to a service: the review is
// compared, what would hold a save back is settled, and the snapshot images are
// there.
func (a *applyRun) readySave(ctx context.Context, saver *core.DataSaver) (*saving, error) {
	found, err := a.lookAtSave(ctx)
	if err != nil {
		return nil, err
	}
	if found.plan.Digest != a.req.Digest {
		return nil, &Error{Reason: ReasonReviewChanged}
	}
	if failed := a.refused(found.plan.Checks, found.plan.DataUnknown); failed != nil {
		return nil, failed
	}
	// Before anything is changed. Runs only end from here on.
	if found.stop, err = a.holdRuns(ctx, found.plan, ""); err != nil {
		return nil, err
	}
	if err := a.ask(ctx, found.plan, ""); err != nil {
		return nil, err
	}
	if applyHook != nil {
		applyHook("gated")
	}
	stopped := map[string]string{}
	for _, c := range found.containers {
		if c.Stops {
			stopped[c.Service] = c.ID
		}
	}
	// What misses its storage could not be started again.
	err = a.bounded(ctx, func(ctx context.Context) error {
		return core.CheckStartStorage(ctx, a.engine, a.stack, a.ev.cfg, stopped)
	})
	if err != nil {
		return nil, a.storageRefusal(err)
	}
	if err := a.settleSaves(ctx, found.plan.Snapshots); err != nil {
		return nil, err
	}
	clear := clearing{saving: map[string]bool{}}
	for _, name := range found.present {
		clear.saving[name] = true
	}
	if err := a.clearLeftovers(ctx, a.engine, savedServices(a.ev.cfg, a.req.Request), clear); err != nil {
		return nil, err
	}
	if err := saver.Prepare(ctx, found.present, a.timeout); err != nil {
		return nil, a.storageRefusal(err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// A pull can take long: the containers must still be as they were reviewed.
	now, err := a.lookAtSave(ctx)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(now.containers, found.containers) {
		return nil, &Error{Reason: ReasonReviewChanged}
	}
	// Again, unless they have just said yes.
	if err := a.ask(ctx, found.plan, ""); err != nil {
		return nil, err
	}
	return found, nil
}

func (a *applyRun) lookAtSave(ctx context.Context) (found *saving, err error) {
	err = a.bounded(ctx, func(ctx context.Context) error {
		found, err = a.h.observeSave(ctx, a.ev, a.engine, a.engineID)
		return err
	})
	return found, err
}

// storageRefusal is err, as the checks a request is declined for when it is of
// missing storage.
func (a *applyRun) storageRefusal(err error) error {
	storage, ok := errors.AsType[*orchestrator.StorageError](err)
	if !ok {
		return err
	}
	refusal := a.ev.storageFailure(storage)
	a.failed = refusal.Checks
	return refusal
}

// buildSave lists what the request does. a.mu is held.
func (a *applyRun) buildSave(found *saving) {
	a.byKey = map[string]*item{}
	a.byService = map[string]*item{}
	a.known = map[string]string{}
	a.jobIDs = map[string]string{}
	a.created = map[string]bool{}
	for _, step := range found.plan.Snapshots {
		it := a.addItem(Resource{Kind: Snapshot, Name: step.Service, Service: step.Service}, VerbSave)
		if step.Action == SnapshotNotNeeded {
			it.res.State, it.res.Detail = ResourceNotNeeded, step.Detail
		}
		i := slices.IndexFunc(found.containers, func(c savedContainer) bool { return c.Service == step.Service && c.Stops })
		if i < 0 {
			continue
		}
		c := found.containers[i]
		restarted := a.addItem(Resource{Kind: Container, Name: c.Name, Service: c.Service}, VerbRestart)
		restarted.res.ContainerID, restarted.res.ImageID = c.ID, c.ImageID
		a.byService[c.Service], a.known[c.ID] = restarted, c.Name
	}
}

// saveEach saves the services one after another. A cancel lets the one at hand
// end, and nothing starts after it.
func (a *applyRun) saveEach(ctx context.Context, saver *core.DataSaver, found *saving) error {
	var errs []error
	for _, name := range found.present {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		goOn, err := a.saveOne(ctx, saver, name)
		errs = append(errs, err)
		if !goOn {
			break
		}
	}
	return errors.Join(errs...)
}

// saveOne saves one service and has it running again before it returns. goOn
// says that the next one may be saved.
func (a *applyRun) saveOne(ctx context.Context, saver *core.DataSaver, name string) (goOn bool, _ error) {
	var data, container *item
	a.with(func() { data, container = a.byKey[key(Snapshot, name)], a.byService[name] })
	failed := saver.Save(ctx, name, a.timeout, func() error {
		var started error
		a.with(func() {
			if container == nil { // it was started after the review
				res := Resource{Kind: Container, Name: a.ev.cfg.Services[name].EffectiveContainerName(a.stack, name), Service: name}
				container = a.addItem(res, VerbRestart)
				a.byService[name] = container
			}
			started = a.start(container)
		})
		return started
	})
	if applyHook != nil {
		applyHook("saved")
	}
	stopped, down := saver.PutBack(ctx, name)
	if down != nil {
		down = fmt.Errorf("service %q: %w", name, down)
	}
	sick := saver.Unhealthy(name)
	a.with(func() {
		a.saveEnded(data, failed)
		a.putBackEnded(container, stopped, down, failed)
		if sick != nil {
			// A warning: the data is saved all the same.
			said := cut("; "+a.text(sick), MaxDetailBytes)
			data.res.Detail = strings.TrimPrefix(cut(data.res.Detail, MaxDetailBytes-len(said))+said, "; ")
		}
		goOn = !a.unknown && down == nil && data.res.Reason != ReasonStateUnavailable
	})
	var hooks error
	if saver.Resumed(name) {
		hooks = a.around().AfterStart(ctx, []string{name})
		// Nothing more is changed after a job whose end is not known.
		a.with(func() { goOn = goOn && !a.unknown })
	}
	return goOn, errors.Join(failed, down, hooks)
}

// saveEnded notes a save that did not succeed. A save whose end is not known,
// or whose container may still be writing, leaves the whole request unknown.
// a.mu is held.
func (a *applyRun) saveEnded(it *item, err error) {
	if err == nil {
		return
	}
	a.reason = ReasonSnapshotFailed
	failure, ok := errors.AsType[*core.SnapshotError](err)
	unsure := ok && (failure.State == core.SnapshotUnknown || failure.Writing)
	// One that was never recorded has not been ended yet.
	if it.res.State == ResourceNotAttempted {
		state := ResourceFailed
		if unsure {
			state = ResourceUnknown
		}
		a.failAs(it, state, ReasonSnapshotFailed, err)
	}
	if unsure {
		a.unsure(nil, ReasonSnapshotFailed, err)
	}
}

// putBackEnded notes what became of a service that was to be stopped and
// started again. a.mu is held.
func (a *applyRun) putBackEnded(it *item, stopped bool, down, failed error) {
	switch {
	case it == nil:
	case errors.Is(down, core.ErrPutBackUnknown):
		a.unsure(it, ReasonEngineUnavailable, down)
	case down != nil:
		a.fail(it, ReasonEngineError, down)
	case stopped:
		a.done(it)
	case it.begun:
		a.settled(it, ResourceKept, "it was not stopped")
	case failed == nil:
		a.settled(it, ResourceNotNeeded, "it was not running, and was left that way")
	}
}

// tidySaved runs after the saves: what follows an Up's, for the records, the
// images they keep and, after success, the stored copies.
func (a *applyRun) tidySaved(ctx context.Context, engine orchestrator.Engine, err error) {
	var unsure bool
	a.with(func() { unsure = a.unknown || a.saveErr != nil })
	if !unsure {
		a.tidySnapshotData(ctx, engine, err == nil)
	}
}
