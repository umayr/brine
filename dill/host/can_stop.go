package host

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Asking services whether they may be stopped, see "Asking before a stop". It
// runs beside what is done with the runs in the way, under the stack's lock.

// maxStopAnyway bounds the services a request can name.
const maxStopAnyway = 100

func checkStopAnyway(services []string) error {
	if len(services) > maxStopAnyway || slices.ContainsFunc(services, func(s string) bool { return !config.ValidName(s) }) {
		return &Error{Reason: ReasonInvalidRequest, Detail: "StopAnyway names at most 100 services"}
	}
	return nil
}

// takesDown names the containers of what the request takes down.
func (t touched) takesDown() []string {
	var out []string
	for _, c := range t.containers {
		out = append(out, c.resource.Name)
	}
	return out
}

// planAsks puts into a plan who will be asked. It runs no job.
func planAsks(ctx context.Context, engine orchestrator.Engine, stack string, plan *Plan, cfg *config.DillConfig, bindRoot string) error {
	if cfg == nil || len(cfg.Asked()) == 0 {
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Services)) {
		if len(cfg.CanStop(name)) > 0 {
			plan.AsksFirst = append(plan.AsksFirst, name)
		}
	}
	does, err := touches(ctx, engine, stack, *plan, cfg, bindRoot)
	if err != nil {
		return err
	}
	asked, err := (&core.Asker{Engine: engine, Stack: stack, Config: cfg}).Asked(ctx, does.takesDown())
	for _, a := range asked {
		plan.Asks = append(plan.Asks, PlanAsk(a))
	}
	return err
}

// stopReadsSecrets reports whether a job that a stop would run reads a secret:
// one of canStop, or of beforeStop, which StopAnyway does not skip.
func (a *applyRun) stopReadsSecrets() bool {
	cfg := a.ev.cfg
	if cfg == nil {
		return false
	}
	var services, asked []string
	for name := range cfg.Services {
		services = append(services, name)
		if !slices.Contains(a.req.StopAnyway, name) {
			asked = append(asked, name)
		}
	}
	return cfg.HookSecrets("canStop", asked) || cfg.HookSecrets("beforeStop", services)
}

// ask asks the services that what is planned takes down, and declines the
// request when one says no. A yes of just now is not asked for again. What is
// taken down is kept for their beforeStop jobs.
func (a *applyRun) ask(ctx context.Context, plan Plan, bindRoot string) error {
	cfg := a.ev.cfg
	if cfg == nil || !cfg.HasHook("canStop") && !cfg.HasHook("beforeStop") {
		return nil
	}
	var does touched
	if err := a.bounded(ctx, func(ctx context.Context) (err error) {
		does, err = touches(ctx, a.engine, a.stack, plan, cfg, bindRoot)
		return err
	}); err != nil {
		return err
	}
	a.down = does.takesDown()
	if !cfg.HasHook("canStop") {
		return nil
	}
	if a.asker == nil {
		a.asker = &core.Asker{Engine: a.engine, Stack: a.stack, Config: a.asking(), Anyway: a.req.StopAnyway, Hidden: a.ev.values}
	}
	err := a.asker.Ask(ctx, a.down)
	no, ok := errors.AsType[*core.NotNowError](err)
	if !ok {
		return err
	}
	refusal := &Error{Reason: ReasonNotNow, Detail: detail(no.Error(), a.ev.values)}
	for _, n := range no.Services {
		refusal.NotNow = append(refusal.NotNow, NotNow(n))
	}
	return refusal
}

// asking is the recipe as its jobs are asked: a request with recorded images
// pulls nothing.
func (a *applyRun) asking() *config.DillConfig {
	if len(a.req.Request.Images) == 0 {
		return a.ev.cfg
	}
	cfg := *a.ev.cfg
	cfg.Jobs = maps.Clone(cfg.Jobs)
	for name := range cfg.Asked() {
		j := *cfg.Jobs[name]
		j.PullPolicy, cfg.Jobs[name] = "never", &j
	}
	return &cfg
}
