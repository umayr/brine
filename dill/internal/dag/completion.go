package dag

import (
	"context"
	"fmt"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

type exitWaiter interface {
	WaitJob(context.Context, string) (orchestrator.JobResult, error)
	InspectJob(context.Context, string) (orchestrator.JobState, error)
}

func waitSuccessfulExit(ctx context.Context, e orchestrator.Engine, id string, n *node) error {
	r, err := e.(exitWaiter).WaitJob(ctx, id)
	if err != nil {
		return fmt.Errorf("waiting for %s to exit: %w", n.name, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !r.Known {
		return fmt.Errorf("unknown exit status for %s", n.name)
	}
	if r.ExitCode != 0 {
		return fmt.Errorf("%w: dependency %s exited with status %d", orchestrator.ErrConditionFailed, n.name, r.ExitCode)
	}
	close(n.completed)
	return nil
}
