package host

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// removing is what stop and down do to a stack: the containers they act on, as
// the engine has them now, in the order they are stopped.
type removing struct {
	plan     Plan
	engineID string
	intent   *orchestrator.RemovalIntent // sorted: dependents first
	states   map[string]string           // container ID to state
	lives    map[string]*orchestrator.LiveConfig
	jobs     []jobContainer // of a whole stack
	images   []imageRef     // teardown
	// tags are Dill's own of the images it kept for the stack, which a
	// teardown drops.
	tags     []orchestrator.KeptImage
	volumes  []string // teardown keeps them
	networks []string // the declared ones, which down keeps
	// owned are a teardown's networks and, when it deletes data, volumes,
	// and scope what was asked of them.
	owned  []orchestrator.Owned
	scope  orchestrator.OwnedScope
	order  *dag.RemovalOrder
	before []string // beforeDown jobs, which down runs first
	after  []string // afterDown jobs, which it runs last
}

// jobContainer is a container a job left, with the outcome it records.
type jobContainer struct {
	Name, ID string
	Running  bool
}

// imageRef is an image a teardown removes, as the engine has it now.
type imageRef struct{ Name, ID string }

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
		return &evaluated{request: request, stack: request.Stack, values: knownValues(nil, nil)}, nil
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
	var targets []orchestrator.RemovalTarget
	if len(request.Services) > 0 {
		for _, name := range request.Services {
			targets = append(targets, orchestrator.RemovalTarget{Name: cfg.Services[name].EffectiveContainerName(stack, name), Service: name})
		}
	} else {
		names, err := engine.ListStack(ctx, stack)
		if err != nil {
			return fail(err)
		}
		for _, name := range names {
			targets = append(targets, orchestrator.RemovalTarget{Name: name})
		}
	}
	intent, err := orchestrator.CaptureRemovalIntent(ctx, engine, stack, targets)
	if err != nil {
		return fail(err)
	}
	out := &removing{engineID: engineID, intent: intent, states: map[string]string{}}
	lives := map[string]*orchestrator.LiveConfig{}
	out.lives = lives
	for _, resource := range intent.Resources {
		live, err := engine.InspectConfig(ctx, resource.Name)
		if err != nil {
			return fail(err)
		}
		status, err := engine.ServiceStatus(ctx, resource.Name)
		if err != nil || status == nil {
			return fail(errors.Join(err, errors.New("no status of "+resource.Name)))
		}
		lives[resource.ID], out.states[resource.ID] = live, status.State
	}
	if request.Action == Down {
		// As dill down does: the beforeDown jobs run before anything is
		// stopped, the afterDown jobs once everything is removed.
		var err error
		out.before, out.after, err = core.PlanDownHooks(ctx, engine, intent, cfg)
		switch {
		case errors.Is(err, core.ErrManualJobRequired):
			return nil, &Error{Reason: ReasonJobRequired, Detail: detail(err.Error(), ev.values)}
		case errors.Is(err, core.ErrJobBlocked), errors.Is(err, core.ErrDownHooksUnavailable):
			return nil, &Error{Reason: ReasonInvalidRequest, Detail: detail(err.Error(), ev.values)}
		case errors.Is(err, orchestrator.ErrOwnershipConflict):
			return nil, &Error{Reason: ReasonOwnershipConflict, Detail: detail(err.Error(), ev.values)}
		case err != nil:
			return fail(err)
		}
		if request.AllowBrokerRemoval && len(out.before)+len(out.after) > 0 {
			return nil, &Error{Reason: ReasonInvalidRequest, Detail: "AllowBrokerRemoval reads no secret files, and the recipe's down hooks run jobs that may need them"}
		}
	}
	if out.order, err = dag.NewRemovalOrder(cfg, stack); err != nil {
		return nil, &Error{Reason: ReasonInvalidConfig, Detail: detail(err.Error(), ev.values)}
	}
	orderRemoval(out.order, cfg, intent.Resources, lives)

	verb := VerbRemove
	if request.Action == Stop {
		verb = VerbStop
	}
	whole := len(request.Services) == 0
	changes := []Change{}
	for _, resource := range intent.Resources {
		v := verb
		switch {
		case request.Action == Stop && stopped(liveState{State: out.states[resource.ID], Live: lives[resource.ID]}):
			v = VerbNone
		case request.Action == Remove && out.states[resource.ID] == "running":
			// As dill rm does, a running container is left, and what it
			// depends on stays with it.
			v = VerbKeep
		}
		changes = append(changes, Change{Resource: Resource{Kind: Container, Name: resource.Name, Service: resource.Service}, Verb: v})
	}
	if request.Action != Stop && whole {
		if out.jobs, err = jobContainers(ctx, engine, stack); err != nil {
			return fail(err)
		}
		for _, job := range out.jobs {
			v := VerbRemove
			if request.Action == Remove && job.Running {
				v = VerbKeep
			}
			changes = append(changes, Change{Resource: Resource{Kind: Container, Name: job.Name}, Verb: v})
		}
	}
	_, checks := orchestrator.Unwrap(engine).(orchestrator.OwnedEngine)
	if request.Action == Down && whole || request.Action == Teardown && !checks {
		// As dill down does, the network goes last. Both adapters keep a network
		// they cannot remove by identity, and Apply reports that as kept.
		changes = append(changes, Change{Resource: Resource{Kind: Network, Name: stack}, Verb: VerbRemove})
		if out.networks, err = orchestrator.StackNetworks(ctx, engine, stack); err != nil {
			return fail(err)
		}
		for _, network := range out.networks {
			changes = append(changes, Change{Resource: Resource{Kind: Network, Name: network}, Verb: VerbKeep})
		}
	}
	if request.Action == Teardown {
		if request.DeleteVolumes && !checks {
			return nil, &Error{Reason: ReasonUnsupported, Detail: "this engine cannot check a volume before deleting it"}
		}
		out.scope = orchestrator.OwnedScope{Stack: stack, Recipe: cfg, Leaving: map[string]bool{}, Data: request.DeleteVolumes}
		for _, resource := range intent.Resources {
			out.scope.Leaving[resource.ID] = true
		}
		for _, job := range out.jobs {
			out.scope.Leaving[job.ID] = true
		}
		if request.DeleteVolumes {
			file, err := h.readSnapshots(engineID, stack)
			if err != nil {
				return nil, err
			}
			out.scope.Snapshots = slices.ContainsFunc(file.Records, func(r SnapshotRecord) bool { return r.State != SnapshotRemoved })
		}
		if out.owned, err = orchestrator.ReviewOwned(ctx, engine, out.scope); err != nil {
			return fail(err)
		}
		for _, o := range out.owned {
			v, why := VerbRemove, o.Note
			if o.Keep != "" {
				v, why = VerbKeep, o.Keep
			}
			changes = append(changes, Change{Resource: Resource{Kind: ResourceKind(o.Kind), Name: o.Name}, Verb: v, Detail: why})
		}
		if !request.DeleteVolumes {
			if out.volumes, err = engine.ListStackVolumes(ctx, stack); err != nil {
				return fail(err)
			}
			slices.Sort(out.volumes)
			for _, volume := range out.volumes {
				changes = append(changes, Change{Resource: Resource{Kind: Volume, Name: volume}, Verb: VerbKeep})
			}
		}
		// Before the recipe's images: the engine removes none by ID while it
		// has another name.
		if keeper, ok := engine.(orchestrator.ImageKeeper); ok {
			if out.tags, err = orchestrator.KeptImages(ctx, keeper, stack); err != nil {
				return fail(err)
			}
		}
		services := map[string]string{}
		for name := range cfg.Services {
			services[orchestrator.KeptRepository(stack, name)] = name
		}
		for _, k := range out.tags {
			changes = append(changes, Change{Resource: Resource{Kind: Image, Name: k.Ref, Service: services[k.Repository]}, Verb: VerbRemove})
		}
		seen := map[string]bool{}
		for _, name := range slices.Sorted(maps.Keys(cfg.Services)) {
			image := cfg.Services[name].Image
			if image == "" || seen[image] {
				continue
			}
			seen[image] = true
			id, err := engine.LocalImageID(ctx, image)
			if err != nil {
				return fail(err)
			}
			if id != "" {
				out.images = append(out.images, imageRef{Name: image, ID: id})
				changes = append(changes, Change{Resource: Resource{Kind: Image, Name: image}, Verb: VerbRemove})
			}
		}
	}
	out.plan = Plan{Stack: stack, Action: request.Action, Changes: changes, Hooks: []Hook{}}
	for _, hook := range []struct {
		phase string
		jobs  []string
	}{{"beforeDown", out.before}, {"afterDown", out.after}} {
		for _, job := range hook.jobs {
			out.plan.Hooks = append(out.plan.Hooks, Hook{Phase: hook.phase, Job: job, Manual: cfg.Jobs[job].Manual()})
		}
	}
	type reviewed struct {
		Name, Service, ID, Verb string
	}
	var items []reviewed
	for i, resource := range intent.Resources {
		items = append(items, reviewed{resource.Name, resource.Service, resource.ID, string(changes[i].Verb)})
	}
	review := marshal(struct {
		Request    Request
		Stack      string
		Engine     string
		Containers []reviewed
		Jobs       []jobContainer
		Volumes    []string
		Networks   []string             `json:",omitempty"`
		Owned      []orchestrator.Owned `json:",omitempty"`
		Images     []imageRef
		Kept       []orchestrator.KeptImage `json:",omitempty"`
		Before     []string
		After      []string
	}{request, stack, engineID, items, out.jobs, out.volumes, out.networks, out.owned, out.images, out.tags, out.before, out.after})
	if review == nil {
		return nil, &Error{Reason: ReasonInternal}
	}
	out.plan.Digest = h.state.Sign(review)
	return out, nil
}

// orderRemoval puts dependents first. A recipe says so: a consumer of a
// network depends on its owner there, so its order already has consumers first,
// and a second sort would only break it. A stack found by its labels has no
// edges, so the engine's record of who shares whose network decides.
func orderRemoval(order *dag.RemovalOrder, cfg *config.DillConfig, resources []orchestrator.OwnedResource, lives map[string]*orchestrator.LiveConfig) {
	order.SortResources(resources)
	if cfg == nil {
		consumersFirst(resources, lives)
	}
}

// consumersFirst orders what was found by its labels, from the engine's record
// of who shares whose network.
func consumersFirst(resources []orchestrator.OwnedResource, lives map[string]*orchestrator.LiveConfig) {
	shared := map[string]string{}
	for _, r := range resources {
		shared[r.ID] = orchestrator.SharedNetwork(lives[r.ID])
	}
	orchestrator.ConsumersFirst(resources, shared)
}

// jobContainers lists the containers the stack's jobs left, with their IDs.
func jobContainers(ctx context.Context, engine orchestrator.Engine, stack string) ([]jobContainer, error) {
	jobs, ok := engine.(orchestrator.JobEngine)
	if !ok {
		return nil, nil
	}
	names, err := jobs.ListJobs(ctx, stack)
	if err != nil {
		return nil, err
	}
	var out []jobContainer
	for _, name := range names {
		state, err := jobs.InspectJob(ctx, name)
		if errors.Is(err, orchestrator.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if state.Labels[orchestrator.JobStackLabel] != stack {
			return nil, orchestrator.ErrOwnershipConflict
		}
		out = append(out, jobContainer{Name: name, ID: state.ID, Running: state.Running})
	}
	slices.SortFunc(out, func(a, b jobContainer) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}
