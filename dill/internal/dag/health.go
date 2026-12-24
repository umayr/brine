package dag

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Preflight does everything that can fail before a running service is touched.
// It resolves the images of services about to be created, per their pull
// policy, verifies that every "healthy" dependency without a declared
// healthcheck gets an enabled one from its image (the existing container's when
// it stays), and then probes each new container spec. Apart from pulled images
// it leaves the engine as it found it. timeout bounds it all but the pulls,
// which have their own limit (Pull). Run calls it; callers that mutate before
// Run must call it first.
func (g *Graph) Preflight(ctx context.Context, engine orchestrator.Engine, stackName string, timeout time.Duration, actions map[string]Action, mkSink MakePullSink) error {
	ctx, stop := NewClock(ctx, timeout)
	defer stop()

	// Only an up leaves probes to clean; start and restart change no spec.
	removeProbes := func() error {
		if slices.ContainsFunc(g.nodes, func(n *node) bool { a := actions[n.name]; return a != ActionStart && a != ActionRestart }) {
			return engine.RemoveProbes(ctx, stackName)
		}
		return nil
	}
	// A caller that journals its first change pulls before it.
	if g.beforeChange == nil {
		if err := removeProbes(); err != nil {
			return err
		}
	}
	nodes := slices.Clone(g.nodes)
	slices.SortFunc(nodes, func(a, b *node) int { return strings.Compare(a.name, b.name) })
	changing := slices.DeleteFunc(slices.Clone(nodes), func(n *node) bool {
		a := actions[n.name]
		return a != ActionCreate && a != ActionRecreate
	})
	if err := resolveImages(ctx, engine, changing, mkSink, g.recoverPanics); err != nil {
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
			test, err = engine.ImageHealthTest(orchestrator.WithPlatform(ctx, n.svc.Platform), n.svc.ImageRef())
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
	// What a replacement carries is read before anything is removed.
	if err := carryVolumes(ctx, engine, stackName, nodes, actions); err != nil {
		return err
	}
	// Probes come last: every check that does not need a container goes first.
	if g.beforeChange != nil {
		if err := g.beforeChange(ctx); err != nil {
			return err
		}
		if err := removeProbes(); err != nil {
			return err
		}
	}
	if err := ensureAddressedNetworks(ctx, engine, stackName, changing); err != nil {
		return err
	}
	if err := probeSpecs(ctx, engine, stackName, changing); err != nil {
		return err
	}
	if g.alsoProbe != nil {
		if err := g.alsoProbe(ctx); err != nil {
			return err
		}
	}
	g.preflighted = true
	return nil
}

func resolveImages(ctx context.Context, engine orchestrator.Engine, changing []*node, mkSink MakePullSink, recoverPanics bool) error {
	pulls, pullCtx := errgroup.WithContext(ctx)
	pulls.SetLimit(maxConcurrentStarts)
	for _, n := range changing {
		n := n
		pulls.Go(func() (err error) {
			if recoverPanics {
				defer Recover(&err)
			}
			if err := maybePull(pullCtx, engine, n.svc, mkSink(n.name)); err != nil {
				return fmt.Errorf("service %q: %w", n.name, err)
			}
			return nil
		})
	}
	return pulls.Wait()
}

func probeSpecs(ctx context.Context, engine orchestrator.Engine, stackName string, changing []*node) error {
	for _, n := range changing {
		if err := engine.ProbeService(ctx, n.name, n.svc, stackName); err != nil {
			var rejected *orchestrator.ProbeError
			if errors.As(err, &rejected) {
				return err // already names the service
			}
			if errors.As(err, new(*orchestrator.StorageError)) {
				return err // so does this
			}
			return fmt.Errorf("service %q: %w", n.name, err)
		}
	}
	return nil
}

// ensureAddressedNetworks creates, before anything is removed or started, the
// networks with a driver or subnets that the changing services join: an engine
// may refuse one, as for a parent interface only it can see.
func ensureAddressedNetworks(ctx context.Context, engine orchestrator.Engine, stack string, changing []*node) error {
	var nets []config.ResolvedNetwork
	for _, n := range changing {
		resolved, err := n.svc.ResolveNetworks(stack, n.name)
		if err != nil {
			return fmt.Errorf("service %q: %w", n.name, err)
		}
		for _, r := range resolved {
			if r.Settings != nil {
				nets = append(nets, r)
			}
		}
	}
	if len(nets) == 0 {
		return nil
	}
	e, ok := engine.(interface {
		EnsureAddressedNetworks(context.Context, string, []config.ResolvedNetwork) error
	})
	if !ok {
		return fmt.Errorf("cannot create declared networks")
	}
	return e.EnsureAddressedNetworks(ctx, stack, nets)
}
