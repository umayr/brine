package dag

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/umayr/dill/internal/config"
	"github.com/umayr/dill/internal/orchestrator"
)

// Preflight does everything that can fail before a running service is touched.
// It resolves the images of services about to be created, per their pull
// policy, probes each of those services' container specs, and verifies that
// every "healthy" dependency without a declared healthcheck gets an enabled one
// from its image (the existing container's when it stays). It changes no
// existing container or network; probing creates missing named volumes. Run
// calls it; callers that mutate before Run must call it first.
func (g *Graph) Preflight(ctx context.Context, engine orchestrator.Engine, stackName string, timeout time.Duration, actions map[string]Action, mkSink MakePullSink) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Only an up leaves probes to clean; start and restart change no spec.
	if slices.ContainsFunc(g.nodes, func(n *node) bool { a := actions[n.name]; return a != ActionStart && a != ActionRestart }) {
		if err := engine.RemoveProbes(ctx, stackName); err != nil {
			return err
		}
	}
	nodes := slices.Clone(g.nodes)
	slices.SortFunc(nodes, func(a, b *node) int { return strings.Compare(a.name, b.name) })
	if err := probe(ctx, engine, stackName, nodes, actions, mkSink); err != nil {
		return err
	}
	for _, n := range nodes {
		if !n.imageHealth {
			continue
		}
		var test []string
		switch actions[n.name] {
		case ActionCreate, ActionRecreate:
			var err error
			test, err = engine.ImageHealthTest(orchestrator.WithPlatform(ctx, n.svc.Platform), n.svc.Image)
			if err != nil {
				return fmt.Errorf("service %q: %w", n.name, err)
			}
		default:
			containerName := n.svc.EffectiveContainerName(stackName, n.name)
			live, err := engine.InspectConfig(ctx, containerName)
			if err != nil {
				return fmt.Errorf("service %q: inspect health check: %w", n.name, err)
			}
			if err := orchestrator.CheckOwnership(containerName, stackName, n.name, live); err != nil {
				return err
			}
			test = live.HealthTest
		}
		if !config.HealthCheckEnabled(test) {
			return fmt.Errorf("service %q: a dependency requires it to be healthy, but it declares no healthcheck and its image defines no enabled HEALTHCHECK", n.name)
		}
	}
	g.preflighted = true
	return nil
}

// probe resolves images for the services about to be created or recreated, then
// probes them prerequisites first: an engine fills an empty named volume from
// the first container that mounts it.
func probe(ctx context.Context, engine orchestrator.Engine, stackName string, nodes []*node, actions map[string]Action, mkSink MakePullSink) error {
	var changing []*node
	seen := map[*node]bool{}
	var visit func(*node)
	visit = func(n *node) {
		if seen[n] {
			return
		}
		seen[n] = true
		for _, dep := range n.deps {
			visit(dep)
		}
		if a := actions[n.name]; a == ActionCreate || a == ActionRecreate {
			changing = append(changing, n)
		}
	}
	for _, n := range nodes {
		visit(n)
	}
	pulls, pullCtx := errgroup.WithContext(ctx)
	pulls.SetLimit(maxConcurrentStarts)
	for _, n := range changing {
		n := n
		pulls.Go(func() error {
			if err := maybePull(pullCtx, engine, n.svc, mkSink(n.name)); err != nil {
				return fmt.Errorf("service %q: %w", n.name, err)
			}
			return nil
		})
	}
	if err := pulls.Wait(); err != nil {
		return err
	}
	for _, n := range changing {
		if err := engine.ProbeService(ctx, n.name, n.svc, stackName); err != nil {
			var rejected *orchestrator.ProbeError
			if errors.As(err, &rejected) {
				return err // already names the service
			}
			return fmt.Errorf("service %q: %w", n.name, err)
		}
	}
	return nil
}
