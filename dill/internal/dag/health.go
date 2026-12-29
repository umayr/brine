package dag

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Preflight does everything that can fail before a running service is touched.
// It resolves the images of services about to be created, per their pull
// policy, verifies that every "healthy" dependency without a declared
// healthcheck gets an enabled one from its image (the existing container's when
// it stays), and then probes each new container spec. Apart from pulled images
// it leaves the engine as it found it. o.Timeout bounds it all but the pulls,
// which have their own limit (Pull). Run calls it; callers that mutate before
// Run must call it first.
func (g *Graph) Preflight(ctx context.Context, o Options) error {
	ctx, stop := NewClock(ctx, o.Timeout)
	defer stop()

	// Only an up leaves probes to clean; start and restart change no spec.
	removeProbes := func() error {
		if slices.ContainsFunc(g.nodes, func(n *node) bool { a := o.Actions[n.name]; return a != ActionStart && a != ActionRestart }) {
			return o.Engine.RemoveProbes(ctx, o.Stack)
		}
		return nil
	}
	// A caller that journals its first change pulls before it.
	if o.BeforeChange == nil {
		if err := removeProbes(); err != nil {
			return err
		}
	}
	nodes := slices.Clone(g.nodes)
	slices.SortFunc(nodes, func(a, b *node) int { return strings.Compare(a.name, b.name) })
	changing := slices.DeleteFunc(slices.Clone(nodes), func(n *node) bool {
		a := o.Actions[n.name]
		return a != ActionCreate && a != ActionRecreate
	})
	if err := resolveImages(ctx, o, changing); err != nil {
		return err
	}
	for _, n := range changing {
		var files []config.ResolvedSecret
		if o.Start.Files != nil {
			files = o.Start.Files.Mounts[n.name]
		}
		if err := orchestrator.PrepareVariables(ctx, o.Engine, n.svc.ImageRef(), n.svc.Entrypoint, n.svc.Command, files); err != nil {
			return fmt.Errorf("service %q: %w", n.name, err)
		}
	}
	for _, n := range nodes {
		if !n.imageHealth {
			continue
		}
		var test []string
		switch o.Actions[n.name] {
		case ActionCreate, ActionRecreate:
			var err error
			test, err = o.Engine.ImageHealthTest(ctx, n.svc.ImageRef())
			if err != nil {
				return fmt.Errorf("service %q: %w", n.name, err)
			}
		default:
			containerName := n.svc.EffectiveContainerName(o.Stack, n.name)
			live, err := o.Engine.InspectConfig(ctx, containerName)
			if err != nil {
				return fmt.Errorf("service %q: inspect health check: %w", n.name, err)
			}
			if err := orchestrator.CheckOwnership(containerName, o.Stack, n.name, live); err != nil {
				return err
			}
			test = live.HealthTest
		}
		if !config.HealthCheckEnabled(test) {
			return fmt.Errorf("service %q: a dependency requires it to be healthy, but it declares no healthcheck and its image defines no enabled HEALTHCHECK", n.name)
		}
	}
	// What a replacement carries is read before anything is removed.
	if err := carryVolumes(ctx, o.Engine, o.Stack, nodes, o.Actions); err != nil {
		return err
	}
	// Probes come last: every check that does not need a container goes first.
	if o.BeforeChange != nil {
		if err := o.BeforeChange(ctx); err != nil {
			return err
		}
		if err := removeProbes(); err != nil {
			return err
		}
	}
	if err := ensureAddressedNetworks(ctx, o.Engine, o.Stack, changing); err != nil {
		return err
	}
	if err := probeSpecs(ctx, o, changing); err != nil {
		return err
	}
	if o.AlsoProbe != nil {
		if err := o.AlsoProbe(ctx); err != nil {
			return err
		}
	}
	g.preflighted = true
	return nil
}

func resolveImages(ctx context.Context, o Options, changing []*node) error {
	pulls, pullCtx := errgroup.WithContext(ctx)
	pulls.SetLimit(maxConcurrentStarts)
	for _, n := range changing {
		pulls.Go(func() (err error) {
			if o.RecoverPanics {
				defer Recover(n.name, &err)
			}
			if err := o.pullAsConfigured(pullCtx, n.name, n.svc); err != nil {
				return fmt.Errorf("service %q: %w", n.name, err)
			}
			return nil
		})
	}
	return pulls.Wait()
}

// probeSpecs probes the services side by side, but those that mount the same
// volume one after another: an engine mounts a volume to read from a probe, and
// what one reads must not depend on another. The error is that of the first
// service, in their order, that fails.
func probeSpecs(ctx context.Context, o Options, changing []*node) error {
	volumes := make([][]string, len(changing))
	for i, n := range changing {
		mounts, _ := n.svc.NormalizedVolumes() // its probe says what is wrong
		for _, m := range mounts {
			if m.Type == "volume" && m.Source != "" {
				volumes[i] = append(volumes[i], m.EngineName(o.Stack))
			}
		}
	}
	share := func(i, j int) bool {
		return slices.ContainsFunc(volumes[i], func(v string) bool { return slices.Contains(volumes[j], v) })
	}
	errs := make([]error, len(changing))
	failed := len(changing) // the first that did
	SideBySide(ctx, true, len(changing), share, func(i int) func() error {
		if i > failed {
			return nil
		}
		n := changing[i]
		return func() error { return probeSpec(ctx, o, n) }
	}, func(i int, err error) bool {
		if err != nil {
			errs[i], failed = err, min(failed, i)
		}
		return err != nil && ctx.Err() != nil
	})
	if failed < len(changing) {
		return errs[failed]
	}
	return nil
}

func probeSpec(ctx context.Context, o Options, n *node) error {
	err := o.Engine.ProbeService(ctx, n.name, n.svc, o.Stack, o.Start)
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*orchestrator.ProbeError](err); ok {
		return err // already names the service
	}
	if errors.As(err, new(*orchestrator.StorageError)) {
		return err // so does this
	}
	return fmt.Errorf("service %q: %w", n.name, err)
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
	return engine.EnsureAddressedNetworks(ctx, stack, nets)
}
