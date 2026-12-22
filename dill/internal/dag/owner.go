package dag

import (
	"context"
	"fmt"
	"time"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// A crash-looping owner runs for a moment between restarts, so an owner with a
// restart policy has to stay up this long before a consumer is replaced.
const (
	ownerSettle = 2 * time.Second
	ownerPoll   = 200 * time.Millisecond
)

// waitOwner waits until the owner's network can be joined. The engine refuses
// to create a consumer otherwise, which must be known before the consumer it
// replaces is removed.
func waitOwner(ctx context.Context, engine orchestrator.Engine, id, owner, restartPolicy string) error {
	settle := ownerSettle
	if restartPolicy == "" || restartPolicy == "no" {
		settle = 0
	}
	// The engine's own start time is compared, not read against this clock: a
	// restart can be too quick to be seen as a state.
	var up time.Time
	started := ""
	for {
		status, err := engine.ServiceStatus(ctx, id)
		if err != nil {
			return fmt.Errorf("network owner %q: %w", owner, err)
		}
		state, startedAt := "", ""
		if status != nil {
			state, startedAt = status.State, status.StartedAt
		}
		switch {
		case state == "running":
			if up.IsZero() || startedAt != started {
				up, started = time.Now(), startedAt
			}
			if time.Since(up) >= settle {
				return nil
			}
		case orchestrator.RestartPending(state, restartPolicy):
			up = time.Time{}
		default:
			return fmt.Errorf("network owner %q is not running (%s)", owner, state)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("network owner %q did not stay running: %w", owner, ctx.Err())
		case <-time.After(ownerPoll):
		}
	}
}
