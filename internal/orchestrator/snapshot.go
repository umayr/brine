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

// ErrSnapshotRunning refuses to start a service whose snapshot command may
// still be running.
var ErrSnapshotRunning = errors.New("a snapshot command may still be running")

// The labels of a snapshot's container and marker besides the job ones.
const (
	SnapshotRunLabel     = "dill.snapshot-run"
	SnapshotRequestLabel = "dill.snapshot-request"
	SnapshotHostLabel    = "dill.snapshot-host"
)

// SnapshotMarkerEngine keeps the markers of host commands: an empty volume,
// named as the service's snapshot container, that is there from before the
// command starts until it is known to have stopped. It is how what cannot read
// the host's records sees the command. It has none of a stack's own labels, so
// it is in no list of its volumes.
type SnapshotMarkerEngine interface {
	// InspectVolume returns nil, nil when there is no such volume.
	InspectVolume(context.Context, string) (*VolumeInfo, error)
	CreateSnapshotMarker(ctx context.Context, name string, labels map[string]string) error
	// RemoveSnapshotMarker removes a volume that is a marker; an absent one is
	// no error.
	RemoveSnapshotMarker(ctx context.Context, name string) error
}

// SnapshotMarker returns the labels of a service's marker, or nil when there is
// none.
func SnapshotMarker(ctx context.Context, engine any, stack, service string) (map[string]string, error) {
	markers, ok := engine.(SnapshotMarkerEngine)
	if !ok {
		return nil, nil
	}
	v, err := markers.InspectVolume(ctx, SnapshotContainerName(stack, service))
	if err != nil {
		return nil, fmt.Errorf("service %q: look for its snapshot marker: %w", service, err)
	}
	if v == nil || v.Labels[JobStackLabel] != stack || v.Labels[JobNameLabel] != config.SnapshotWorkload(service) {
		return nil, nil
	}
	return v.Labels, nil
}

// RunningSnapshot returns the service's snapshot container if it is running.
func RunningSnapshot(ctx context.Context, engine any, stack, service string) (*JobState, error) {
	jobs, ok := engine.(JobEngine)
	if !ok {
		return nil, nil
	}
	state, err := jobs.InspectJob(ctx, SnapshotContainerName(stack, service))
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("service %q: look for its snapshot container: %w", service, err)
	case state.Running && state.Labels[JobStackLabel] == stack && state.Labels[JobNameLabel] == config.SnapshotWorkload(service):
		return &state, nil
	}
	return nil, nil
}

// SnapshotContainerRefusal is why a service whose snapshot container runs is
// not started.
func SnapshotContainerRefusal(stack, service string) error {
	name := SnapshotContainerName(stack, service)
	return fmt.Errorf("%w: service %q is not started while container %s runs, which may still be writing its data; let it finish, or stop it with `docker stop %s` or `podman stop %s`, then try again",
		ErrSnapshotRunning, service, name, name, name)
}

// SnapshotMarkerRefusal is why a service with a marker is not started.
func SnapshotMarkerRefusal(stack, service, command, runID string) error {
	name := SnapshotContainerName(stack, service)
	return fmt.Errorf("%w: service %q is not started while host command %q (run %s) may still be writing its data; a host agent settles it, or once the command is known to have ended, remove its marker with `docker volume rm %s` or `podman volume rm %s`",
		ErrSnapshotRunning, service, command, runID, name, name)
}

// CheckSnapshotIdle is called before a service is started. A command an earlier
// run left behind may still be writing the service's data.
func CheckSnapshotIdle(ctx context.Context, engine any, stack string, services ...string) error {
	for _, service := range services {
		running, err := RunningSnapshot(ctx, engine, stack, service)
		if err != nil {
			return err
		}
		if running != nil {
			return SnapshotContainerRefusal(stack, service)
		}
		marker, err := SnapshotMarker(ctx, engine, stack, service)
		if err != nil {
			return err
		}
		if marker != nil {
			return SnapshotMarkerRefusal(stack, service, marker[SnapshotHostLabel], marker[SnapshotRunLabel])
		}
	}
	return nil
}
