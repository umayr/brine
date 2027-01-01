package host

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// The beforeStop and afterStart jobs of a request, see "Before a stop and after
// a start": how they are planned and recorded.

func hooksAround(cfg *config.DillConfig) bool {
	return cfg != nil && (cfg.HasHook("beforeStop") || cfg.HasHook("afterStart"))
}

// planHooks lists in a plan the beforeStop jobs of what it takes down and what
// runs, and the afterStart jobs of what it starts. It runs nothing.
func planHooks(ctx context.Context, engine orchestrator.Engine, stack string, plan *Plan, cfg *config.DillConfig, bindRoot string) error {
	if !hooksAround(cfg) {
		return nil
	}
	does, err := touches(ctx, engine, stack, *plan, cfg, bindRoot)
	if err != nil {
		return err
	}
	stopping, err := (&core.Around{Engine: engine, Stack: stack, Config: cfg}).Stopping(ctx, does.takesDown())
	if err != nil {
		return err
	}
	var starting []string
	for _, c := range plan.Changes {
		switch c.Verb {
		case VerbCreate, VerbRecreate, VerbRestart, VerbStart:
			if c.Resource.Kind == Container {
				starting = append(starting, c.Resource.Service)
			}
		}
	}
	rest := slices.DeleteFunc(slices.Clone(plan.Hooks), func(h Hook) bool { return h.Phase == "beforeStop" || h.Phase == "afterStart" })
	plan.Hooks = append(append(hooksFor(cfg, "beforeStop", stopping), rest...), hooksFor(cfg, "afterStart", starting)...)
	return nil
}

// hooksFor are the jobs of that hook of the services, each once.
func hooksFor(cfg *config.DillConfig, phase string, services []string) []Hook {
	out := []Hook{}
	for _, service := range slices.Sorted(slices.Values(services)) {
		for _, job := range cfg.HookJobs(service, phase) {
			i := slices.IndexFunc(out, func(h Hook) bool { return h.Job == job })
			if i < 0 {
				j := cfg.Jobs[job]
				i, out = len(out), append(out, Hook{Phase: phase, Job: job, Exec: j != nil && j.RunIn != ""})
			}
			out[i].Services = append(out[i].Services, service)
		}
	}
	return out
}

// around runs the beforeStop and afterStart jobs of the request.
func (a *applyRun) around() *core.Around {
	return &core.Around{Engine: a.wrap(a.engine), Stack: a.stack, Config: a.ev.cfg, Anyway: a.req.StopAnyway,
		Hidden: a.hiding(), Limit: a.timeout, Begin: a.beginHook}
}

// beforeStop runs the beforeStop jobs of what ask found to be taken down.
func (a *applyRun) beforeStop(ctx context.Context) error {
	return a.around().BeforeStop(ctx, a.down)
}

// beginHook records a job of beforeStop or afterStart as it runs. The one with
// an image is recorded by the engine too, as every job is.
func (a *applyRun) beginHook(h core.HookRun) (func(core.HookEnd), error) {
	var it *item
	var refused error
	a.with(func() {
		if a.unknown {
			refused = orchestrator.ErrHalted // nothing more is changed
			return
		}
		if it = a.byKey[key(JobRun, h.Job)]; it == nil {
			it = a.addItem(Resource{Kind: JobRun, Name: h.Job}, VerbRun)
		}
		it.exec = a.ev.cfg.Jobs[h.Job].RunIn != ""
		if refused = a.start(it); refused != nil {
			return
		}
		// One that ran before in this request has a step again.
		if a.did.enter(stepOf(it), it.res.Resource) {
			a.save()
		}
		a.hooking = true
	})
	if refused != nil {
		return nil, refused
	}
	began := time.Now()
	return func(end core.HookEnd) {
		if end.Err != nil && it.exec {
			values, whole := a.secretValues()
			out := failedOutput(it.res.Resource, end.Output, end.Cut, values, whole)
			a.with(func() {
				if len(a.wrote) < outputContainers {
					a.wrote = append(a.wrote, out)
				}
			})
		}
		a.with(func() {
			a.hooking = false
			// As the deployment's time limit does not count a hook's job,
			// neither does the time in which its reads are repeated.
			a.readUntil = a.readUntil.Add(time.Since(began))
			switch {
			case errors.Is(end.Err, core.ErrUnknownEnd):
				// The engine's own recording may have said so of an image job.
				if it.res.State != ResourceUnknown {
					a.unsure(it, ReasonJobFailed, end.Err)
				}
			case end.Err == nil:
				a.done(it)
				a.did.leave(it.res.Resource, StepDone, "")
				a.save()
			case errors.Is(end.Err, context.Canceled):
				// The request ends it, and its step.
			case it.res.State != ResourceUnknown:
				a.ended(it, ResourceFailed, ReasonJobFailed, end.Err)
			}
		})
	}, nil
}
