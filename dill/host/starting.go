package host

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// starting is a start or restart of existing containers: which, as they are
// now, and what it would do to each.
type starting struct {
	plan     Plan
	engineID string
	selected map[string]*config.Service // with the dependencies, unless NoDeps
	graph    *dag.Graph
	ids      map[string]string // container name to ID
	names    []string          // of the services, in start order
	restart  map[string]bool   // services stopped before they are started
	order    *dag.RemovalOrder
	left     []string // the services an earlier save left something of
}

func starts(action Action) bool { return action == Start || action == Restart }

// checkStart refuses fields that start and restart do not have.
func checkStart(r Request) error {
	refuse := func(why string) error { return &Error{Reason: ReasonInvalidRequest, Detail: why} }
	switch {
	case !starts(r.Action):
		return &Error{Reason: ReasonInternal}
	case r.Stack == "":
		return refuse("Stack is required")
	case r.Recipe == nil:
		return refuse(string(r.Action) + " needs a recipe")
	case r.NoDeps && len(r.Services) == 0:
		return refuse("NoDeps needs Services")
	case r.JobName != "" || r.RetryJob || r.Prune || r.ForceRecreate || r.AllowPrivileged || r.ForceImageRemoval || r.DeleteVolumes || r.AllowBrokerRemoval || r.Rollback || r.Recover != "" || r.Pull != PullAsConfigured:
		return refuse("a field does not apply to " + string(r.Action))
	case r.Timeout < 0:
		return refuse("negative timeout")
	}
	return nil
}

func (h *Host) evaluateStart(ctx context.Context, request Request) (*evaluated, error) {
	if err := checkStart(request); err != nil {
		return nil, err
	}
	return h.evaluateRecipe(ctx, request)
}

// prepareStart plans a start or restart and changes nothing.
func (h *Host) prepareStart(ctx context.Context, request Request) (*starting, error) {
	ev, err := h.evaluateStart(ctx, request)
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
	return h.observeStart(ctx, ev, engine, engineID)
}

// selection is the services a start or restart is about: those named and what
// they depend on, or only those named with NoDeps.
func selection(cfg *config.DillConfig, request Request) map[string]*config.Service {
	selected := cfg.Services
	if len(request.Services) > 0 {
		selected = map[string]*config.Service{}
		queue := slices.Clone(request.Services)
		for len(queue) > 0 {
			name := queue[0]
			queue = queue[1:]
			if selected[name] != nil || cfg.Services[name] == nil {
				continue
			}
			selected[name] = cfg.Services[name]
			if !request.NoDeps {
				queue = append(queue, cfg.Services[name].DependsOn...)
			}
		}
	}
	if request.NoDeps {
		alone := map[string]*config.Service{}
		for name, service := range selected {
			copied := *service
			copied.DependsOn = nil
			alone[name] = &copied
		}
		selected = alone
	}
	return selected
}

// observeStart reads what a start or restart would act on. Apply reads it again
// under the locks, and the two must have the same digest.
func (h *Host) observeStart(ctx context.Context, ev *evaluated, engine orchestrator.Engine, engineID string) (*starting, error) {
	request, cfg, stack := ev.request, ev.cfg, ev.stack
	fail := func(err error) (*starting, error) { return nil, planError(ctx, err, ev.values) }
	if err := h.notMoving(ctx, engine, engineID, stack); err != nil {
		return fail(err)
	}
	// A clone: what shares a network is added, and the recipe stays as it is.
	selected := maps.Clone(selection(cfg, request))
	sharers, err := core.WithSharers(ctx, engine, stack, cfg, selected, request.Services, request.Action == Restart, request.NoDeps)
	if errors.Is(err, core.ErrNetworkOwnerStopped) {
		return nil, &Error{Reason: ReasonInvalidRequest, Detail: err.Error() + ": start it first"}
	}
	if err != nil {
		return fail(err)
	}
	order, err := config.DependencyOrder(selected)
	if err != nil {
		return nil, &Error{Reason: ReasonInvalidConfig, Detail: detail(err.Error(), ev.values)}
	}
	out := &starting{engineID: engineID, selected: selected, ids: map[string]string{}, names: order}
	out.restart = map[string]bool{}
	for _, name := range order {
		if request.Action == Restart && (len(request.Services) == 0 || slices.Contains(request.Services, name)) || slices.Contains(sharers, name) {
			out.restart[name] = true
		}
	}
	// Each container has to be there: start never creates one.
	states := map[string]string{}
	for _, name := range order {
		container := selected[name].EffectiveContainerName(stack, name)
		_, err := engine.InspectConfig(ctx, container)
		if errors.Is(err, orchestrator.ErrNotFound) {
			return nil, &Error{Reason: ReasonInvalidRequest, Detail: "service " + name + " has no container: use up"}
		}
		if err != nil {
			return fail(err)
		}
		status, err := engine.ServiceStatus(ctx, container)
		if err != nil || status == nil {
			return fail(errors.Join(err, errors.New("no status of "+container)))
		}
		states[name] = status.State
	}
	ids, err := orchestrator.DirectStartIDs(ctx, engine, stack, selected, cfg.Files, len(request.Services) == 0)
	switch {
	case errors.Is(err, orchestrator.ErrPrivilegeDenied):
		return nil, &Error{Reason: ReasonPrivilegeRequired, Detail: "start and restart do not run privileged services"}
	case errors.As(err, new(*orchestrator.ReadError)):
		// The engine did not answer a read: that is not a refusal.
		return fail(err)
	case err != nil:
		// As the dill command, which gives this one answer for every reason.
		return nil, &Error{Reason: ReasonBrokerManaged}
	}
	out.ids = ids
	left, err := h.leftovers(ctx, engine, engineID, stack, order)
	if err != nil {
		return fail(err)
	}
	// What the request accepts is started once nothing of it still runs.
	accept, others := accepting(request), map[string]*leftover{}
	for name, l := range left {
		if !accept[name] || !l.restore || l.container != "" && !l.acknowledged {
			others[name] = l
		}
	}
	if err := blocking(others, stack); err != nil {
		return fail(err)
	}
	out.left = slices.Sorted(maps.Keys(left))
	if out.graph, err = dag.Build(selected); err != nil {
		return nil, &Error{Reason: ReasonInvalidConfig, Detail: detail(err.Error(), ev.values)}
	}
	actions := map[string]dag.Action{}
	for name := range selected {
		actions[name] = dag.ActionStart
	}
	// A dependency that has to be healthy must be able to say so, before a
	// restart stops anything.
	if err := out.graph.Preflight(ctx, dag.Options{Engine: engine, Stack: stack, Timeout: ev.timeout(), Actions: actions}); err != nil {
		return fail(err)
	}
	if out.order, err = dag.NewRemovalOrder(cfg, stack); err != nil {
		return nil, &Error{Reason: ReasonInvalidConfig, Detail: detail(err.Error(), ev.values)}
	}

	type reviewed struct{ Name, Service, ID, Verb string }
	var items []reviewed
	changes := []Change{}
	for _, name := range order {
		container := selected[name].EffectiveContainerName(stack, name)
		verb := VerbStart
		switch {
		case out.restart[name]:
			verb = VerbRestart
		case states[name] == "running":
			verb = VerbNone
		}
		changes = append(changes, Change{Resource: Resource{Kind: Container, Name: container, Service: name}, Verb: verb})
		items = append(items, reviewed{container, name, ids[container], string(verb)})
	}
	out.plan = Plan{Stack: stack, Action: request.Action, Changes: changes, Hooks: []Hook{}, DataUnknown: dataUnknown(left)}
	for _, name := range order {
		if l := left[name]; l != nil && l.restore && accept[name] {
			status, text, remedy := unknownCheck(request, l)
			out.plan.Checks = append(out.plan.Checks, Check{ID: CheckSnapshot, Status: status, Resource: Resource{Kind: Snapshot, Name: name, Service: name}, Detail: text, Remedy: remedy})
		}
	}
	review := marshal(struct {
		Request    Request
		Stack      string
		Engine     string
		Config     json.RawMessage
		Containers []reviewed
	}{request, stack, engineID, marshal(cfg), items})
	if review == nil {
		return nil, &Error{Reason: ReasonInternal}
	}
	out.plan.Digest = h.state.Sign(review)
	if err := h.planRuns(ctx, engine, engineID, stack, &out.plan, cfg, ""); err != nil {
		return fail(err)
	}
	return out, nil
}

// timeout is how long a start or restart waits for health.
func (ev *evaluated) timeout() time.Duration {
	if ev.request.Timeout != 0 {
		return ev.request.Timeout
	}
	return defaultTimeout
}
