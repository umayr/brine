package dag

import (
	"context"
	"errors"
	"fmt"

	logger "github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// carryVolumes notes the anonymous volumes each replaced container holds, and
// says which, so that the data can be found if the replacement never happens.
//
// A network owner's consumers are removed between two preflights: the first,
// which still sees them as replacements, notes what they hold, and the second,
// which sees them as creations, leaves that in place.
func carryVolumes(ctx context.Context, engine orchestrator.Engine, stackName string, nodes []*node, actions map[string]Action) error {
	for _, n := range nodes {
		if actions[n.name] != ActionRecreate {
			continue
		}
		said := len(n.carried) > 0
		live, err := engine.InspectConfig(ctx, n.svc.EffectiveContainerName(stackName, n.name))
		if errors.Is(err, orchestrator.ErrNotFound) {
			continue
		}
		if err == nil {
			n.carried, err = orchestrator.CarriedVolumes(n.svc, live)
		}
		if err != nil {
			return fmt.Errorf("service %q: %w", n.name, err)
		}
		if said {
			continue
		}
		// A warning, so that it is printed: it is how the data is found if
		// this process dies before the replacement has it.
		for _, v := range n.carried {
			logger.Warn("carrying data volume to the new container", "service", n.name, "name", v.Source, "path", v.Target)
		}
	}
	return nil
}
