package host

import (
	"context"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// maxActorBytes bounds who a run is said to be asked for by.
const maxActorBytes = 200

// checkAsked refuses a cause or an actor that the request cannot record.
func checkAsked(request ApplyRequest) error {
	switch {
	case request.Request.Action != JobStart:
		if request.Cause != "" || request.Actor != "" {
			return &Error{Reason: ReasonInvalidRequest, Detail: "Cause and Actor apply to job_start only"}
		}
	case !slices.Contains([]JobRunCause{"", JobRunByPerson, JobRunBySchedule, JobRunAfterDeploy}, request.Cause):
		return &Error{Reason: ReasonInvalidRequest, Detail: "Cause is person, schedule or after_deploy"}
	case len(request.Actor) > maxActorBytes:
		return &Error{Reason: ReasonInvalidRequest, Detail: "Actor is at most 200 bytes"}
	}
	return nil
}

// runJob is Apply of the job actions. It takes the locks that start takes, and
// goes through the same engine that records every change.
func (a *applyRun) runJob(ctx context.Context) (Result, error) {
	h, r := a.h, a.req.Request
	ev, err := h.evaluateJob(ctx, r)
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
	var found *jobbing
	err = a.bounded(ctx, func(ctx context.Context) (err error) {
		found, err = h.observeJob(ctx, ev, engine, engineID)
		return err
	})
	if err != nil {
		return a.finish(ctx, err)
	}
	if found.plan.Digest != a.req.Digest {
		return a.finish(ctx, &Error{Reason: ReasonReviewChanged})
	}
	a.jobbing = found
	if applyHook != nil {
		applyHook("gated")
	}
	a.with(a.buildJob)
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
	if r.Action == JobStart {
		return a.finish(ctx, a.startJobs(ctx))
	}
	return a.finish(ctx, core.RunJob(ctx, a.wrap(engine), a.stack, ev.cfg, r.JobName, r.RetryJob))
}

// buildJob lists the jobs the request runs. a.mu is held.
func (a *applyRun) buildJob() {
	a.byKey = map[string]*item{}
	a.byService = map[string]*item{}
	a.known = map[string]string{}
	a.jobIDs = map[string]string{}
	a.created = map[string]bool{}
	for _, change := range a.jobbing.plan.Changes {
		it := &item{res: ResourceResult{Resource: change.Resource, Verb: change.Verb, State: ResourceNotAttempted}}
		if change.Verb == VerbKeep {
			it.res.State = ResourceKept
		}
		a.items = append(a.items, it)
		a.byKey[key(JobRun, change.Resource.Name)] = it
		if change.Verb == VerbKeep {
			continue
		}
		// The request does nothing to the services a job needs: it only tells
		// that it waits for them, and why one was not ready.
		for _, service := range a.ev.cfg.Jobs[change.Resource.Name].DependsOn {
			if s := a.ev.cfg.Services[service]; s != nil {
				res := Resource{Kind: Container, Name: s.EffectiveContainerName(a.stack, service), Service: service}
				a.byKey[key(Container, res.Name)] = &item{res: ResourceResult{Resource: res, Verb: VerbNone}}
			}
		}
	}
}

// needed notes which container a service that a job needs has.
func (a *applyRun) needed(name string, live *orchestrator.LiveConfig) {
	a.with(func() {
		if a.jobbing != nil && live != nil && a.byKey[key(Container, name)] != nil {
			a.known[live.ID] = name
		}
	})
}
