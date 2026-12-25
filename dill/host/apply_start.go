package host

import (
	"context"
	"errors"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// runStart is Apply of a start or restart. It takes the locks up takes,
// secrets lock included: the recipe's secret files are checked as the dill
// command does, and no container is created.
func (a *applyRun) runStart(ctx context.Context) (Result, error) {
	h, r := a.h, a.req.Request
	ev, err := h.evaluateStart(ctx, r)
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
	if a.files, err = h.secretFiles(ctx, ev); err != nil {
		return a.finish(ctx, err)
	}
	ctx = config.WithSecretFiles(ctx, a.files)

	ctx, a.stop = context.WithCancel(ctx)
	defer a.stop()
	a.timeout = ev.timeout()
	engine, err := h.connect(ctx)
	if err != nil {
		return a.finish(ctx, err)
	}
	defer engine.Close()
	a.engine, a.engineID = engine, engineID
	var found *starting
	err = a.bounded(ctx, func(ctx context.Context) (err error) {
		found, err = h.observeStart(ctx, ev, engine, engineID)
		return err
	})
	if err != nil {
		return a.finish(ctx, err)
	}
	if found.plan.Digest != a.req.Digest {
		return a.finish(ctx, &Error{Reason: ReasonReviewChanged})
	}
	a.starting = found
	if applyHook != nil {
		applyHook("gated")
	}
	if err := a.checkStartStorage(ctx); err != nil {
		return a.finish(ctx, err)
	}
	if err := a.clearLeftovers(ctx, engine, found.left, clearing{accepting: accepting(r)}); err != nil {
		return a.finish(ctx, err)
	}
	a.with(a.buildStart)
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
	return a.finish(ctx, a.runStartSteps(ctx, ev.timeout()))
}

// checkStartStorage declines a start or restart of what misses its storage.
// A restart would otherwise leave down what still runs.
func (a *applyRun) checkStartStorage(ctx context.Context) error {
	starting := map[string]string{}
	for _, change := range a.starting.plan.Changes {
		if change.Verb != VerbNone {
			starting[change.Resource.Service] = a.starting.ids[change.Resource.Name]
		}
	}
	err := a.bounded(ctx, func(ctx context.Context) error {
		return core.CheckStartStorage(ctx, a.engine, a.stack, a.ev.cfg, starting)
	})
	var storage *orchestrator.StorageError
	if errors.As(err, &storage) {
		refusal := a.ev.storageFailure(storage)
		a.failed, err = refusal.Checks, refusal
	}
	return err
}

// buildStart lists what the request does. a.mu is held.
func (a *applyRun) buildStart() {
	a.byKey = map[string]*item{}
	a.byService = map[string]*item{}
	a.known = map[string]string{}
	a.jobIDs = map[string]string{}
	a.created = map[string]bool{}
	if applyHook != nil {
		applyHook("build")
	}
	for _, change := range a.starting.plan.Changes {
		it := &item{res: ResourceResult{Resource: change.Resource, Verb: change.Verb, State: ResourceNotAttempted, ContainerID: a.starting.ids[change.Resource.Name]}}
		a.items = append(a.items, it)
		a.byKey[key(Container, change.Resource.Name)] = it
		a.byService[change.Resource.Service] = it
		a.known[it.res.ContainerID] = change.Resource.Name
		if change.Verb == VerbNone {
			it.res.State = ResourceDone
		}
	}
}

// runStartSteps stops the containers a restart is for, dependents first, and
// then starts them all, dependencies first, and waits as the dill command does.
func (a *applyRun) runStartSteps(ctx context.Context, timeout time.Duration) error {
	r := a.req.Request
	s := a.starting
	var stopErr error
	if r.Action == Restart {
		var stopped []string
		stopped, stopErr = a.stopForRestart(ctx)
		if stopErr != nil && len(stopped) == 0 {
			return stopErr
		}
		// Whatever else fails or cancels the restart, these are started again.
		s.graph.Begun(stopped...)
	}
	actions := map[string]dag.Action{}
	for name := range s.selected {
		actions[name] = dag.ActionStart
	}
	s.graph.RecoverPanics(true)
	return errors.Join(stopErr, s.graph.Run(ctx, a.wrap(a.engine), a.stack, timeout, actions, a.progress, discardSinks))
}

// stopForRestart stops the requested containers by the IDs reviewed, dependents
// first, and returns the services it stopped.
func (a *applyRun) stopForRestart(ctx context.Context) (stopped []string, err error) {
	s := a.starting
	var errs []error
	resources := make([]struct{ name, service, id string }, 0, len(s.names))
	for _, name := range s.names {
		container := s.selected[name].EffectiveContainerName(a.stack, name)
		if len(a.req.Request.Services) == 0 || s.asked[name] {
			resources = append(resources, struct{ name, service, id string }{container, name, s.ids[container]})
		}
	}
	// Stop order is the reverse of start order, as the dill command's.
	for i := len(resources) - 1; i >= 0; i-- {
		resource := resources[i]
		if err := s.order.Check(resource.service); err != nil {
			errs = append(errs, err)
			continue
		}
		err := a.take(ctx, resource.name, resource.id, true, false, nil, func(c context.Context) error {
			return a.engine.StopService(c, resource.id)
		}, nil)
		if err != nil {
			s.order.KeepPrerequisites(resource.service)
			errs = append(errs, err)
		} else {
			stopped = append(stopped, resource.service)
		}
		if a.halted() || ctx.Err() != nil {
			errs = append(errs, a.cancelled(ctx))
			break
		}
	}
	return stopped, errors.Join(errs...)
}
