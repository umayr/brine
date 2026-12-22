package host

import (
	"context"
	"os"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// ensureMarker leaves the state marker: an empty volume, labelled
// dill.state-marker, that names StateDir. While it exists, the dill CLI deploys
// a stack on this engine only under the same stack lock as [Host.Apply], and
// refuses when it cannot open StateDir. Removing the volume returns the CLI to
// working without a lock; the next Open or Apply leaves it again.
func (h *Host) ensureMarker(ctx context.Context) error {
	engine, err := h.connect(ctx)
	if err != nil {
		return err
	}
	defer engine.Close()
	return h.markOn(ctx, engine)
}

// markOn leaves the state marker through an engine connection the caller owns.
func (h *Host) markOn(ctx context.Context, engine orchestrator.Engine) error {
	markers, ok := engine.(orchestrator.StateMarkerEngine)
	if !ok {
		return &Error{Reason: ReasonInternal}
	}
	marker := orchestrator.NewStateMarker(h.stateDir, os.Geteuid(), h.state.MarkerToken())
	if err := markers.EnsureStateMarker(ctx, marker); err != nil {
		return engineError(ctx, ReasonEngineUnavailable, err, nil)
	}
	return nil
}
