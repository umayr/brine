package core

import (
	"context"
	"fmt"
	"github.com/umayr/dill/internal/config"
	"github.com/umayr/dill/internal/dag"
	"github.com/umayr/dill/internal/orchestrator"
	"github.com/umayr/dill/internal/plan"
	"sort"
)

// Prepare the two-phase owner replacement. Capture all affected identities and
// make images available before detaching any running consumer.
func prepareNamespaceReplacement(ctx context.Context, e DeployEngine, stack string, cfg *Config, p *plan.Plan, sink dag.MakePullSink) (*orchestrator.RemovalIntent, map[string]string, error) {
	kinds := map[string]plan.ChangeKind{}
	for _, c := range p.Changes {
		if c.Kind != plan.KindRemove {
			kinds[c.Service] = c.Kind
		}
	}
	var targets []orchestrator.RemovalTarget
	owners := map[string]string{}
	images := map[string]*config.Service{}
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
		images[n] = s
		images[owner] = os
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
	if len(intent.Resources) != len(targets) || len(intent.DownHookDigests) != 0 {
		return nil, nil, fmt.Errorf("namespace consumers changed or have recorded down hooks; retained")
	}
	for n, s := range images {
		ok, err := e.ImageExists(orchestrator.WithPlatform(ctx, s.Platform), s.Image)
		if err != nil {
			return nil, nil, err
		}
		if ok {
			continue
		}
		if s.PullPolicy == "never" {
			return nil, nil, fmt.Errorf("service %q must have a prepared image before namespace replacement", n)
		}
		out := sink(n)
		out.Begin()
		err = e.PullImage(orchestrator.WithPlatform(ctx, s.Platform), s.Image, out)
		out.Done()
		if err != nil {
			return nil, nil, fmt.Errorf("prepare namespace replacement %q: %w", n, err)
		}
	}
	return intent, owners, nil
}
