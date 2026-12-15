package dag

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/umayr/dill/internal/config"
	"github.com/umayr/dill/internal/orchestrator"
)

// PreflightHealth verifies that every "healthy" dependency without a declared
// healthcheck gets an enabled one from its image: the resolved image for a
// service about to be created, otherwise the existing container. It may pull a
// missing image but changes no container, network or volume. Run calls it;
// callers that mutate before Run must call it first.
func (g *Graph) PreflightHealth(ctx context.Context, engine orchestrator.Engine, stackName string, timeout time.Duration, actions map[string]Action, mkSink MakePullSink) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	nodes := slices.Clone(g.nodes)
	slices.SortFunc(nodes, func(a, b *node) int { return strings.Compare(a.name, b.name) })
	for _, n := range nodes {
		if !n.imageHealth {
			continue
		}
		var test []string
		switch actions[n.name] {
		case ActionCreate, ActionRecreate:
			if err := maybePull(ctx, engine, n.svc, mkSink(n.name)); err != nil {
				return fmt.Errorf("service %q: %w", n.name, err)
			}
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
	g.healthChecked = true
	return nil
}
