package core

import (
	"context"
	"fmt"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
	"slices"
	"sort"
)

// Prepare the two-phase owner replacement: capture all affected identities
// before detaching any running consumer. Graph.Preflight has already resolved
// the images of the replacements.
func prepareNamespaceReplacement(ctx context.Context, e DeployEngine, stack string, cfg *Config, p *plan.Plan) (*orchestrator.RemovalIntent, map[string]string, error) {
	kinds := map[string]plan.ChangeKind{}
	for _, c := range p.Changes {
		if c.Kind != plan.KindRemove {
			kinds[c.Service] = c.Kind
		}
	}
	var targets []orchestrator.RemovalTarget
	owners := map[string]string{}
	for n, s := range cfg.Services {
		owner := s.NetworkOwner
		if owner == "" {
			continue
		}
		kind, ok := kinds[owner]
		if !ok {
			continue
		}
		if kind == plan.KindRestart {
			return nil, nil, fmt.Errorf("network owner %q cannot restart in place; replace with its consumers", owner)
		}
		if kind != plan.KindRecreate {
			continue
		}
		consumerKind, included := kinds[n]
		if !included || consumerKind == plan.KindCreate {
			continue
		}
		if consumerKind != plan.KindRecreate {
			return nil, nil, fmt.Errorf("network owner %q requires consumer %q recreation", owner, n)
		}
		os := cfg.Services[owner]
		id, err := orchestrator.OwnedID(ctx, e, os.EffectiveContainerName(stack, owner), stack, owner)
		if err != nil {
			return nil, nil, err
		}
		if id == "" || (owners[owner] != "" && owners[owner] != id) {
			return nil, nil, fmt.Errorf("network owner %q changed before detach", owner)
		}
		owners[owner] = id
		targets = append(targets, orchestrator.RemovalTarget{Name: s.EffectiveContainerName(stack, n), Service: n})
	}
	if len(targets) == 0 {
		return &orchestrator.RemovalIntent{Stack: stack}, owners, nil
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].Name < targets[j].Name })
	intent, err := orchestrator.CaptureRemovalIntent(ctx, e, stack, targets)
	if err != nil {
		return nil, nil, err
	}
	if len(intent.Resources) != len(targets) || slices.ContainsFunc(intent.Resources, func(r orchestrator.OwnedResource) bool { return intent.DownHooks(r.ID) != "" }) {
		return nil, nil, fmt.Errorf("namespace consumers changed or have recorded down hooks; retained")
	}
	return intent, owners, nil
}
