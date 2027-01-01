package host

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// jobbing is a run of one job, and the jobs that run after it, as they are now.
type jobbing struct {
	plan     Plan
	engineID string
	steps    []core.JobStep
}

// checkJob refuses fields that the job actions do not have.
func checkJob(r Request) error {
	refuse := func(why string) error { return &Error{Reason: ReasonInvalidRequest, Detail: why} }
	switch {
	case r.Action != Job && r.Action != JobStart:
		return &Error{Reason: ReasonInternal}
	case r.Stack == "":
		return refuse("Stack is required")
	case r.Recipe == nil:
		return refuse(string(r.Action) + " needs a recipe")
	case r.JobName == "":
		return refuse("JobName is required")
	case len(r.Services) > 0 || r.NoDeps || r.Prune || r.ForceRecreate || r.AllowPrivileged || r.ForceImageRemoval || r.DeleteVolumes || r.AllowBrokerRemoval || r.Rollback || r.Recover != "" || r.Pull != PullAsConfigured:
		return refuse("a field does not apply to " + string(r.Action))
	case r.Timeout != 0:
		// A job has the timeout of its own definition.
		return refuse("Timeout does not apply to " + string(r.Action) + ": a job has its own")
	}
	return nil
}

func (h *Host) evaluateJob(ctx context.Context, request Request) (*evaluated, error) {
	if err := checkJob(request); err != nil {
		return nil, err
	}
	ev, err := h.evaluateRecipe(ctx, request)
	if err != nil {
		return nil, err
	}
	if j := ev.cfg.Jobs[request.JobName]; j != nil && j.RunIn != "" {
		return nil, &Error{Reason: ReasonInvalidRequest, Detail: "job " + request.JobName + " has runIn, so only canStop runs it"}
	}
	if ev.cfg.Jobs[request.JobName] == nil {
		return nil, &Error{Reason: ReasonInvalidRequest, Detail: "unknown job"}
	}
	return ev, nil
}

// prepareJob plans a job and changes nothing.
func (h *Host) prepareJob(ctx context.Context, request Request) (*jobbing, error) {
	ev, err := h.evaluateJob(ctx, request)
	if err != nil {
		return nil, err
	}
	if err := h.secretFiles(ctx, ev); err != nil {
		return nil, err
	}
	engine, err := h.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer engine.Close()
	engineID, err := h.identify(ctx, engine)
	if err != nil {
		return nil, err
	}
	return h.observeJob(ctx, ev, engine, engineID)
}

// observeJob reads what the job would run. Apply reads it again under the
// locks, and the two must have the same digest.
func (h *Host) observeJob(ctx context.Context, ev *evaluated, engine orchestrator.Engine, engineID string) (*jobbing, error) {
	request := ev.request
	if err := h.notMoving(ctx, engine, engineID, ev.stack); err != nil {
		return nil, planError(ctx, err, ev.values)
	}
	if err := h.jobBusy(ctx, engine, engineID, ev); err != nil {
		return nil, planError(ctx, err, ev.values)
	}
	steps, err := core.PlanJob(h.recordedJobs(ctx, func() string { return engineID }, ev.stack), engine, ev.stack, ev.cfg, request.JobName, request.RetryJob)
	switch {
	case errors.Is(err, core.ErrManualJobRequired):
		return nil, &Error{Reason: ReasonJobRequired, Detail: detail(err.Error(), ev.values), Job: core.ManualJob(err)}
	case errors.Is(err, core.ErrJobBlocked):
		return nil, &Error{Reason: ReasonInvalidRequest, Detail: detail(err.Error(), ev.values)}
	case errors.Is(err, orchestrator.ErrOwnershipConflict):
		return nil, &Error{Reason: ReasonOwnershipConflict, Detail: detail(err.Error(), ev.values)}
	case err != nil:
		return nil, planError(ctx, err, ev.values)
	}
	out := &jobbing{engineID: engineID, steps: steps}
	changes := []Change{}
	runs := map[string]*config.Job{}
	for _, step := range steps {
		change := Change{Resource: Resource{Kind: JobRun, Name: step.Name}, Verb: VerbRun}
		if step.Manual {
			change.Verb = VerbKeep
		} else {
			runs[step.Name] = ev.cfg.Jobs[step.Name]
			change.Fields = jobFields(ev.cfg.Jobs[step.Name])
		}
		changes = append(changes, change)
	}
	used, err := images(ctx, engine, &config.DillConfig{Jobs: runs}, request)
	if err != nil {
		return nil, planError(ctx, err, ev.values)
	}
	markDefaults(changes, ev.given)
	out.plan = Plan{Stack: ev.stack, Action: request.Action, Changes: changes, Hooks: []Hook{}, Checks: ev.jobChecks(steps), Images: used}
	// Unreadable records leave every command shown.
	recorded, _ := h.readSnapshots(engineID, ev.stack)
	out.plan.Commands, out.plan.CommandsLeftOut = h.planCommands(ev.cfg, recorded.Commands, func(job string) bool { return runs[job] != nil }, false)
	review := marshal(struct {
		Request Request
		Stack   string
		Engine  string
		Config  json.RawMessage
		Steps   []core.JobStep
	}{request, ev.stack, engineID, marshal(ev.cfg), steps})
	if review == nil {
		return nil, &Error{Reason: ReasonInternal}
	}
	out.plan.Digest = h.state.Sign(review)
	return out, nil
}

// jobChain is the jobs that running the named ones runs: each of them, once,
// after the jobs it says run before it. A manual job is only required to have
// succeeded, so it is not among them.
func jobChain(cfg *config.DillConfig, names []string) []string {
	var out []string
	seen := map[string]bool{}
	var visit func(string)
	visit = func(n string) {
		j := cfg.Jobs[n]
		if seen[n] || j == nil || j.Manual() {
			return
		}
		seen[n] = true
		for _, d := range j.AfterJobs {
			visit(d)
		}
		out = append(out, n)
	}
	for _, n := range names {
		visit(n)
	}
	return out
}
