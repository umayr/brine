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
// policy, verifies that every "healthy" dependency without a declared
// healthcheck gets an enabled one from its image (the existing container's when
// it stays), and then probes each new container spec. It changes no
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
	changing := changingNodes(nodes, actions)
	if err := resolveImages(ctx, engine, changing, mkSink); err != nil {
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
	// Probes come last: they create missing named volumes, so every check that
	// does not need a container must already have passed.
	if err := probeSpecs(ctx, engine, stackName, changing); err != nil {
		return err
	}
	g.preflighted = true
	return nil
}

// changingNodes returns the services about to be created or recreated,
// prerequisites first.
func changingNodes(nodes []*node, actions map[string]Action) []*node {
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
	return changing
}

func resolveImages(ctx context.Context, engine orchestrator.Engine, changing []*node, mkSink MakePullSink) error {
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
	return pulls.Wait()
}

// probeSpecs probes the changing services in order: an engine fills an empty
// named volume from the first container that mounts it.
func probeSpecs(ctx context.Context, engine orchestrator.Engine, stackName string, changing []*node) error {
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
