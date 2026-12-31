package host

import (
	"context"
	"errors"
	"slices"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// removing is what a stop, down, rm or teardown does, with its plan.
type removing struct {
	*core.StackRemoval
	plan     Plan
	engineID string
}

// checkRemoval refuses fields that stop and down do not have.
func checkRemoval(r Request) error {
	refuse := func(why string) error { return &Error{Reason: ReasonInvalidRequest, Detail: why} }
	switch {
	case !removes(r.Action):
		return &Error{Reason: ReasonInternal}
	case r.Stack == "":
		return refuse("Stack is required")
	case r.Action == Teardown && r.Recipe == nil:
		return refuse("teardown needs a recipe: it removes the images of its services")
	case len(r.Services) > 0 && r.Recipe == nil:
		return refuse("Services need a recipe: without one only a whole stack is found")
	case r.Action == Teardown && len(r.Services) > 0:
		return refuse("teardown takes the whole stack")
	case r.AllowBrokerRemoval && r.Action == Remove:
		return refuse("AllowBrokerRemoval applies to stop, down and teardown only")
	case r.ForceImageRemoval && r.Action != Teardown:
		return refuse("ForceImageRemoval applies to teardown only")
	case r.DeleteVolumes && r.Action != Teardown:
		return refuse("DeleteVolumes applies to teardown only")
	case r.NoDeps || r.JobName != "" || r.RetryJob || r.Prune || r.ForceRecreate || r.AllowPrivileged || r.Rollback || r.Recover != "" || r.Pull != PullAsConfigured:
		return refuse("a field does not apply to " + string(r.Action))
	case r.Timeout != 0:
		return refuse("Timeout does not apply to " + string(r.Action))
	}
	return nil
}

// removes says whether the action is one of those that take containers away.
func removes(action Action) bool {
	return action == Stop || action == Down || action == Remove || action == Teardown
}

// evaluateRemoval checks a stop or down and evaluates its recipe, if it has
// one. Without one nothing is evaluated: the stack's own labels say what is
// there.
func (h *Host) evaluateRemoval(ctx context.Context, request Request) (*evaluated, error) {
	if err := checkRemoval(request); err != nil {
		return nil, err
	}
	if request.Recipe == nil {
		return &evaluated{request: request, stack: request.Stack, values: config.KnownValues(nil, nil)}, nil
	}
	return h.evaluateRecipe(ctx, request)
}

// prepareRemoval plans a stop or down and changes nothing.
func (h *Host) prepareRemoval(ctx context.Context, request Request) (*removing, error) {
	ev, err := h.evaluateRemoval(ctx, request)
	if err != nil {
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
	return h.observeRemoval(ctx, ev, engine, engineID)
}

// observeRemoval reads what a stop or down would act on. Apply reads it again
// under the locks, and the two must have the same digest.
func (h *Host) observeRemoval(ctx context.Context, ev *evaluated, engine orchestrator.Engine, engineID string) (*removing, error) {
	request, cfg, stack := ev.request, ev.cfg, ev.stack
	fail := func(err error) (*removing, error) { return nil, planError(ctx, err, ev.values) }
	if !request.AllowBrokerRemoval {
		if err := orchestrator.RejectBrokerStack(ctx, engine, stack); err != nil {
			return fail(err)
		}
	}
	if request.DeleteVolumes {
		if err := h.notMoving(ctx, engine, engineID, stack); err != nil {
			return fail(err)
		}
	}
	asked := core.RemovalRequest{Action: core.RemovalAction(request.Action), Stack: stack, Config: cfg, Services: request.Services,
		DeleteVolumes: request.DeleteVolumes, ForceImages: request.ForceImageRemoval}
	if request.DeleteVolumes {
		file, err := h.readSnapshots(engineID, stack)
		if err != nil {
			return nil, err
		}
		asked.Snapshots = slices.ContainsFunc(file.Records, func(r SnapshotRecord) bool { return r.State != SnapshotRemoved })
	}
	r, err := core.ReviewRemoval(h.stoppingRuns(ctx, engineID, stack), engine, asked)
	switch {
	case errors.Is(err, core.ErrManualJobRequired):
		return nil, &Error{Reason: ReasonJobRequired, Detail: detail(err.Error(), ev.values), Job: core.ManualJob(err)}
	case errors.Is(err, core.ErrJobBlocked), errors.Is(err, core.ErrDownHooksUnavailable):
		return nil, &Error{Reason: ReasonInvalidRequest, Detail: detail(err.Error(), ev.values)}
	case err != nil:
		return fail(err)
	case request.AllowBrokerRemoval && len(r.Before)+len(r.After) > 0:
		return nil, &Error{Reason: ReasonInvalidRequest, Detail: "AllowBrokerRemoval reads no secret files, and the recipe's down hooks run jobs that may need them"}
	}
	out := &removing{StackRemoval: r, engineID: engineID}

	verb := VerbRemove
	if request.Action == Stop {
		verb = VerbStop
	}
	changes := []Change{}
	for _, resource := range r.Intent.Resources {
		v, state := verb, r.States[resource.ID]
		switch {
		case request.Action == Stop && stopped(liveState{State: state, Live: r.Intent.Lives[resource.ID]}):
			v, r.Settled[resource.ID] = VerbNone, true
		case r.Leaves(state):
			// As dill rm does, a running container is left, and what it
			// depends on stays with it.
			v = VerbKeep
		}
		changes = append(changes, Change{Resource: Resource{Kind: Container, Name: resource.Name, Service: resource.Service}, Verb: v})
	}
	for _, job := range r.Jobs {
		v := VerbRemove
		if request.Action == Remove && job.Running {
			v = VerbKeep
		}
		changes = append(changes, Change{Resource: Resource{Kind: Container, Name: job.Name}, Verb: v})
	}
	var networks []string
	if request.Action == Down && len(request.Services) == 0 {
		// A down removes no network: they are listed as kept.
		if networks, err = orchestrator.StackNetworks(ctx, engine, stack); err != nil {
			return fail(err)
		}
		for _, network := range networks {
			changes = append(changes, Change{Resource: Resource{Kind: Network, Name: network}, Verb: VerbKeep})
		}
	}
	for _, o := range r.Owned {
		v, why := VerbRemove, o.Note
		if o.Keep != "" {
			v, why = VerbKeep, o.Keep
		}
		changes = append(changes, Change{Resource: Resource{Kind: ResourceKind(o.Kind), Name: o.Name}, Verb: v, Detail: why})
	}
	for _, volume := range r.Volumes {
		changes = append(changes, Change{Resource: Resource{Kind: Volume, Name: volume}, Verb: VerbKeep})
	}
	services := map[string]string{}
	if len(r.Tags) > 0 {
		for name := range cfg.Services {
			services[orchestrator.KeptRepository(stack, name)] = name
		}
	}
	for _, k := range r.Tags {
		changes = append(changes, Change{Resource: Resource{Kind: Image, Name: k.Ref, Service: services[k.Repository]}, Verb: VerbRemove})
	}
	for _, image := range r.Images {
		changes = append(changes, Change{Resource: Resource{Kind: Image, Name: image.Name}, Verb: VerbRemove})
	}
	out.plan = Plan{Stack: stack, Action: request.Action, Changes: changes, Hooks: []Hook{}}
	for _, hook := range []struct {
		phase string
		jobs  []string
	}{{"beforeDown", r.Before}, {"afterDown", r.After}} {
		for _, job := range hook.jobs {
			out.plan.Hooks = append(out.plan.Hooks, Hook{Phase: hook.phase, Job: job, Manual: cfg.Jobs[job].Manual()})
		}
	}
	type reviewed struct {
		Name, Service, ID, Verb string
	}
	var items []reviewed
	for i, resource := range r.Intent.Resources {
		items = append(items, reviewed{resource.Name, resource.Service, resource.ID, string(changes[i].Verb)})
	}
	review := marshal(struct {
		Request    Request
		Stack      string
		Engine     string
		Containers []reviewed
		Jobs       []orchestrator.JobContainer
		Volumes    []string
		Networks   []string             `json:",omitempty"`
		Owned      []orchestrator.Owned `json:",omitempty"`
		Images     []core.ImageRef
		Kept       []orchestrator.KeptImage `json:",omitempty"`
		Before     []string
		After      []string
	}{request, stack, engineID, items, r.Jobs, r.Volumes, networks, r.Owned, r.Images, r.Tags, r.Before, r.After})
	if review == nil {
		return nil, &Error{Reason: ReasonInternal}
	}
	out.plan.Digest = h.state.Sign(review)
	if err := h.planRuns(ctx, engine, engineID, stack, &out.plan, cfg, ""); err != nil {
		return fail(err)
	}
	return out, nil
}
