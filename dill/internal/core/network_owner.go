package core

import (
	"context"
	"fmt"
	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
	"maps"
	"slices"
)

// Prepare the two-phase owner replacement: capture all affected identities
// before detaching any running consumer. Graph.Preflight has already resolved
// the images of the replacements. A consumer is a service the recipe puts on the
// network of one that is replaced, or a container that the engine has on the
// network of one that is replaced or pruned. It changes nothing.
func (d *deployment) prepareNamespaceReplacement(ctx context.Context) error {
	e, stack, cfg := d.engine, d.Stack, d.own
	kinds := map[string]plan.ChangeKind{}
	for _, c := range d.plan.Changes {
		if c.Kind != plan.KindRemove {
			kinds[c.Service] = c.Kind
		}
	}
	targets := map[string]string{} // container to service
	d.run.NetworkOwners = map[string]string{}
	leaving := slices.Clone(d.orphans.Resources)
	for n, s := range cfg.Services {
		if kinds[n] == plan.KindRecreate {
			name := s.EffectiveContainerName(stack, n)
			id, err := orchestrator.OwnedID(ctx, e, name, stack, n)
			if err != nil {
				return err
			}
			if id != "" {
				leaving = append(leaving, orchestrator.OwnedResource{Name: name, Service: n, ID: id})
			}
		}
		owner := s.NetworkOwner
		if owner == "" {
			continue
		}
		kind, ok := kinds[owner]
		if !ok {
			continue
		}
		if kind != plan.KindRecreate {
			continue
		}
		consumerKind, included := kinds[n]
		if !included || consumerKind == plan.KindCreate {
			continue
		}
		if consumerKind != plan.KindRecreate {
			return fmt.Errorf("network owner %q requires consumer %q recreation", owner, n)
		}
		os := cfg.Services[owner]
		id, err := orchestrator.OwnedID(ctx, e, os.EffectiveContainerName(stack, owner), stack, owner)
		if err != nil {
			return err
		}
		bound := d.run.NetworkOwners[owner]
		if id == "" || (bound != "" && bound != id) {
			return fmt.Errorf("network owner %q changed before detach", owner)
		}
		d.run.NetworkOwners[owner] = id
		targets[s.EffectiveContainerName(stack, n)] = n
	}

	consumers, err := orchestrator.ConsumersOf(ctx, e, leaving)
	if err != nil {
		return err
	}
	orphan := func(id string) bool {
		return slices.ContainsFunc(d.orphans.Resources, func(r orchestrator.OwnedResource) bool { return r.ID == id })
	}
	uses := map[string]string{} // among the orphans
	for _, c := range consumers {
		owner := leaving[slices.IndexFunc(leaving, func(r orchestrator.OwnedResource) bool { return r.ID == c.Owner })]
		if orphan(c.ID) { // removed before the replacements are made
			uses[c.ID] = c.Owner
			continue
		}
		service := c.Labels["dill.service"]
		s := cfg.Services[service]
		if c.Labels["dill.managed"] != "true" || c.Labels["dill.stack"] != stack || s == nil ||
			kinds[service] != plan.KindRecreate || s.EffectiveContainerName(stack, service) != c.Name {
			return orchestrator.ConsumerStays(stack, c, owner.Name)
		}
		if d.Rollback {
			return fmt.Errorf("%w: service %q uses the network of %q", ErrRollbackUnsupported, service, owner.Name)
		}
		d.detachEarly = d.detachEarly || orphan(c.Owner)
		targets[c.Name] = service
	}
	d.orphanOrder = d.orphanOrder.Share(d.orphans.Resources, uses)

	d.consumers = &orchestrator.RemovalIntent{Stack: stack}
	if len(targets) == 0 {
		return nil
	}
	var list []orchestrator.RemovalTarget
	for _, name := range slices.Sorted(maps.Keys(targets)) {
		list = append(list, orchestrator.RemovalTarget{Name: name, Service: targets[name]})
	}
	intent, err := orchestrator.CaptureRemovalIntent(ctx, e, stack, list)
	if err != nil {
		return err
	}
	if len(intent.Resources) != len(list) || slices.ContainsFunc(intent.Resources, func(r orchestrator.OwnedResource) bool { return intent.DownHooks(r.ID) != "" }) {
		return fmt.Errorf("namespace consumers changed or have recorded down hooks; retained")
	}
	d.consumers = intent
	return nil
}

// takeAway removes the orphans and detaches the consumers: the orphans first,
// unless a consumer to detach uses the network of one.
func (d *deployment) takeAway(ctx context.Context) error {
	first, then := d.removeOrphans, d.detachConsumers
	if d.detachEarly {
		first, then = then, first
	}
	if err := first(ctx); err != nil {
		return err
	}
	return then(ctx)
}

// restartSharers restarts what shares the network of a service that restarts in
// place, after it: it would be left in the old network, without any.
func restartSharers(out *plan.Plan, services map[string]*config.Service) {
	restarts := map[string]bool{}
	for _, c := range out.Changes {
		restarts[c.Service] = c.Kind == plan.KindRestart
	}
	for i := range out.Changes {
		c := &out.Changes[i]
		if s := services[c.Service]; s != nil && restarts[s.NetworkOwner] && c.Kind == plan.KindNoop {
			c.Kind = plan.KindRestart
			c.Diffs = append(c.Diffs, plan.FieldDiff{Field: "reason", After: "shares the network of " + s.NetworkOwner + ", which restarts"})
		}
	}
}
