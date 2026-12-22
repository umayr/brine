package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/umayr/brine/dill/internal/config"
)

// SnapshotContainerName is the container a service's snapshot command runs in.
// It depends on nothing but the two names, so that it is found without a
// recipe.
func SnapshotContainerName(stack, service string) string {
	sum := sha256.Sum256([]byte(stack + "\x00" + service))
	return "dill-snapshot-" + hex.EncodeToString(sum[:8])
}

// RemovalMarkerName is the marker of a host command that removes a stored
// snapshot of a service. It is not SnapshotContainerName, so that neither this
// version nor 0.31.0 takes it for the marker of a save or a restore.
func RemovalMarkerName(stack, service string) string {
	return SnapshotContainerName(stack, service) + "-remove"
}

// ErrSnapshotRunning refuses to start a service whose snapshot command may
// still be running.
var ErrSnapshotRunning = errors.New("a snapshot command may still be running")

// The labels of a snapshot's container and marker besides the job ones.
const (
	SnapshotRunLabel     = "dill.snapshot-run"
	SnapshotRequestLabel = "dill.snapshot-request"
	SnapshotHostLabel    = "dill.snapshot-host"
	// SnapshotIDLabel is the stored snapshot a removal's marker is for.
	SnapshotIDLabel = "dill.snapshot-id"
	// SnapshotOperationLabel is "restore" on the marker of a restore, which
	// marks the service's data unknown until it succeeds or is accepted.
	SnapshotOperationLabel = "dill.snapshot-operation"
)

// ErrDataUnknown refuses to start a service whose data a restore may have left
// half done.
var ErrDataUnknown = errors.New("data is unknown after a restore")

// DataUnknownRefusal is why a service with the marker of a restore is not
// started.
func DataUnknownRefusal(service, runID string) error {
	return fmt.Errorf("%w: service %q is not started until a restore of it succeeds or its data is accepted (restore run %s); a host agent does either",
		ErrDataUnknown, service, runID)
}

// readers are what looking for leftovers takes of an engine.
type jobReader interface {
	ListJobs(context.Context, string) ([]string, error)
	InspectJob(context.Context, string) (JobState, error)
}

// Unwrap returns the adapter under wrappers that hide what it can read.
func Unwrap(engine any) any {
	for {
		w, ok := engine.(interface{ Unwrap() any })
		if !ok {
			return engine
		}
		next := w.Unwrap()
		if next == nil {
			return engine
		}
		engine = next
	}
}

// SnapshotMarkerEngine keeps the markers of host commands: an empty volume,
// named as the service's snapshot container, that is there from before the
// command starts until it is known to have stopped. It is how what cannot read
// the host's records sees the command. It has none of a stack's own labels, so
// it is in no list of its volumes.
type SnapshotMarkerEngine interface {
	// InspectVolume returns nil, nil when there is no such volume.
	InspectVolume(context.Context, string) (*VolumeInfo, error)
	// ListSnapshotMarkers lists the volumes of a stack's markers.
	ListSnapshotMarkers(ctx context.Context, stack string) ([]VolumeInfo, error)
	CreateSnapshotMarker(ctx context.Context, name string, labels map[string]string) error
	// RemoveSnapshotMarker removes a volume that is a marker; an absent one is
	// no error.
	RemoveSnapshotMarker(ctx context.Context, name string) error
}

// SnapshotMarker returns the labels of a service's marker, or nil when there is
// none.
func SnapshotMarker(ctx context.Context, engine any, stack, service string) (map[string]string, error) {
	return markerLabels(ctx, engine, SnapshotContainerName(stack, service), stack, service)
}

// RemovalMarker is [SnapshotMarker] for the marker of a removal.
func RemovalMarker(ctx context.Context, engine any, stack, service string) (map[string]string, error) {
	return markerLabels(ctx, engine, RemovalMarkerName(stack, service), stack, service)
}

func markerLabels(ctx context.Context, engine any, name, stack, service string) (map[string]string, error) {
	markers, ok := engine.(SnapshotMarkerEngine)
	if !ok {
		return nil, nil
	}
	v, err := markers.InspectVolume(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("service %q: look for its snapshot marker: %w", service, err)
	}
	if v == nil || !snapshotOf(v.Labels, stack, service) {
		return nil, nil
	}
	return v.Labels, nil
}

func snapshotOf(labels map[string]string, stack, service string) bool {
	return labels[JobStackLabel] == stack && labels[JobNameLabel] == config.SnapshotWorkload(service)
}

// SnapshotLeft is what earlier saves and restores of a service left behind.
type SnapshotLeft struct {
	Container *JobState         // a running snapshot container of a save or restore
	Marker    map[string]string // the labels of the service's marker
	// Removing is a running container that removes a stored snapshot. It
	// cannot write the service's data, so it holds no start back.
	Removing *JobState
}

// SnapshotLeftovers looks for what was left behind for services of a stack,
// whether or not a recipe still gives them a snapshot block. It lists the
// stack's containers and markers once each, and inspects only a container that
// is named as one of these services' snapshots.
func SnapshotLeftovers(ctx context.Context, engine any, stack string, services []string) (map[string]SnapshotLeft, error) {
	out := map[string]SnapshotLeft{}
	if len(services) == 0 {
		return out, nil
	}
	engine = Unwrap(engine)
	if jobs, ok := engine.(jobReader); ok {
		names, err := jobs.ListJobs(ctx, stack)
		if err != nil {
			return nil, fmt.Errorf("look for snapshot containers: %w", err)
		}
		for _, service := range services {
			name := SnapshotContainerName(stack, service)
			if !slices.Contains(names, name) {
				continue
			}
			state, err := jobs.InspectJob(ctx, name)
			switch {
			case errors.Is(err, ErrNotFound):
			case err != nil:
				return nil, fmt.Errorf("service %q: look for its snapshot container: %w", service, err)
			case !state.Running || !snapshotOf(state.Labels, stack, service):
			case state.Labels[SnapshotOperationLabel] == removeOperation:
				out[service] = SnapshotLeft{Removing: &state}
			default:
				out[service] = SnapshotLeft{Container: &state}
			}
		}
	}
	if markers, ok := engine.(SnapshotMarkerEngine); ok {
		volumes, err := markers.ListSnapshotMarkers(ctx, stack)
		if err != nil {
			return nil, fmt.Errorf("look for snapshot markers: %w", err)
		}
		for _, service := range services {
			name := SnapshotContainerName(stack, service)
			i := slices.IndexFunc(volumes, func(v VolumeInfo) bool { return v.Name == name && snapshotOf(v.Labels, stack, service) })
			if i >= 0 {
				left := out[service]
				left.Marker = volumes[i].Labels
				out[service] = left
			}
		}
	}
	return out, nil
}

// SnapshotContainerRefusal is why a service whose snapshot container runs is
// not started.
func SnapshotContainerRefusal(stack, service string) error {
	name := SnapshotContainerName(stack, service)
	return fmt.Errorf("%w: service %q is not started while container %s runs, which may still be writing its data; let it finish, or stop it with `docker stop %s` or `podman stop %s`, then try again",
		ErrSnapshotRunning, service, name, name, name)
}

// SnapshotMarkerRefusal is why a service with the marker of a save is not
// started.
func SnapshotMarkerRefusal(stack, service, command, runID string) error {
	name := SnapshotContainerName(stack, service)
	return fmt.Errorf("%w: service %q is not started while host command %q (run %s) may still be writing its data; a host agent settles it, or once the command is known to have ended, remove its marker with `docker volume rm %s` or `podman volume rm %s`",
		ErrSnapshotRunning, service, command, runID, name, name)
}

// CheckSnapshotIdle is called before services are started. A command an earlier
// run left behind may still be writing their data, and a restore that did not
// succeed leaves it unknown.
func CheckSnapshotIdle(ctx context.Context, engine any, stack string, services ...string) error {
	left, err := SnapshotLeftovers(ctx, engine, stack, services)
	if err != nil {
		return err
	}
	for _, service := range slices.Sorted(maps.Keys(left)) {
		switch l := left[service]; {
		case l.Marker[SnapshotOperationLabel] == string(restoreOperation):
			return DataUnknownRefusal(service, l.Marker[SnapshotRunLabel])
		case l.Container != nil:
			return SnapshotContainerRefusal(stack, service)
		case l.Marker != nil:
			return SnapshotMarkerRefusal(stack, service, l.Marker[SnapshotHostLabel], l.Marker[SnapshotRunLabel])
		}
	}
	return nil
}

const (
	restoreOperation = "restore"
	removeOperation  = "remove"
)
