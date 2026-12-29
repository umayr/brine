package core

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

var (
	// needPoll is how often a service that a job needs is looked at.
	needPoll = 500 * time.Millisecond
	// needSpare is what it gets beyond the time its health check can take.
	needSpare = time.Minute
)

// waitFor waits until a service that a job needs is ready. One that is stopped
// is not waited for: nothing starts it. A failure other than the engine's or a
// cancel is [orchestrator.ErrConditionFailed].
func (r *jobRun) waitFor(ctx context.Context, name string, s *config.Service, id string) error {
	limit := dag.HealthWait(s) + needSpare
	out := time.NewTimer(limit)
	defer out.Stop()
	stopped := false
	for {
		ready, err := r.engine.IsReady(ctx, id, s.HasHealthCheck())
		if err != nil {
			return fmt.Errorf("service %q: %w", name, err)
		}
		if ready {
			return nil
		}
		state, err := r.engine.InspectJob(ctx, id)
		if errors.Is(err, orchestrator.ErrNotFound) {
			return fmt.Errorf("%w: service %q has no container any more", orchestrator.ErrConditionFailed, name)
		}
		if err != nil {
			return fmt.Errorf("service %q: %w", name, err)
		}
		// Looked at twice: one that is restarted is stopped for a moment.
		still := stopped
		if stopped = state.Exited || state.Created; stopped && still {
			return fmt.Errorf("%w: service %q is stopped", orchestrator.ErrConditionFailed, name)
		}
		select {
		case <-time.After(needPoll):
		case <-out.C:
			return fmt.Errorf("%w: service %q was not ready after %s", orchestrator.ErrConditionFailed, name, limit)
		case <-ctx.Done():
			return fmt.Errorf("service %q: %w", name, ctx.Err())
		}
	}
}
