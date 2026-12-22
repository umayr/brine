package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/umayr/dill/internal/config"
)

// SnapshotContainerName is the container a service's snapshot command runs in.
// It depends on nothing but the two names, so that it is found without a
// recipe.
func SnapshotContainerName(stack, service string) string {
	sum := sha256.Sum256([]byte(stack + "\x00" + service))
	return "dill-snapshot-" + hex.EncodeToString(sum[:8])
}

// ErrSnapshotRunning refuses to start a service whose snapshot command is still
// running.
var ErrSnapshotRunning = errors.New("a snapshot container is still running")

// CheckSnapshotIdle is called before a service is started. A command an earlier
// run left behind may still be writing the service's data.
func CheckSnapshotIdle(ctx context.Context, engine any, stack string, services ...string) error {
	jobs, ok := engine.(JobEngine)
	if !ok {
		return nil
	}
	for _, service := range services {
		name := SnapshotContainerName(stack, service)
		state, err := jobs.InspectJob(ctx, name)
		switch {
		case errors.Is(err, ErrNotFound):
		case err != nil:
			return fmt.Errorf("service %q: look for its snapshot container: %w", service, err)
		case state.Running && state.Labels[JobStackLabel] == stack && state.Labels[JobNameLabel] == config.SnapshotWorkload(service):
			return fmt.Errorf("%w: service %q is not started while %s runs, which may still be writing its data; let it finish, or stop it with `docker stop %s` or `podman stop %s`, then try again",
				ErrSnapshotRunning, service, name, name, name)
		}
	}
	return nil
}
