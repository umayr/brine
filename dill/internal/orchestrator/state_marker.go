package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"

	podmanvolumes "github.com/containers/podman/v5/pkg/bindings/volumes"
	entitiesTypes "github.com/containers/podman/v5/pkg/domain/entities/types"
	"github.com/docker/docker/api/types/filters"
	volumetypes "github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"
)

// A state marker is an empty volume that says which state folder deploys on
// this engine go through. A program that deploys through Dill's host package
// leaves one, and the CLI takes the same locks in that folder. It carries no
// stack label, so no stack command lists or removes it.
const (
	StateMarkerLabel = "dill.state-marker" // "1"
	StateDirLabel    = "dill.state-dir"    // absolute path of the folder
	StateUIDLabel    = "dill.state-uid"    // user ID that owns the folder
	StateTokenLabel  = "dill.state-token"  // coordination.State.MarkerToken
)

// StateMarker is what a marker names.
type StateMarker struct {
	Name  string
	Dir   string
	UID   int
	Token string
}

// NewStateMarker returns the marker of a folder. Its name follows from the
// path, so a folder has one marker on an engine.
func NewStateMarker(dir string, uid int, token string) StateMarker {
	sum := sha256.Sum256([]byte("dill.state-marker/1\x00" + dir))
	return StateMarker{Name: "dill-state-" + hex.EncodeToString(sum[:8]), Dir: dir, UID: uid, Token: token}
}

func (m StateMarker) labels() map[string]string {
	return map[string]string{StateMarkerLabel: "1", StateDirLabel: m.Dir, StateUIDLabel: strconv.Itoa(m.UID), StateTokenLabel: m.Token}
}

func markerOf(name string, labels map[string]string) StateMarker {
	uid, err := strconv.Atoi(labels[StateUIDLabel])
	if err != nil {
		uid = -1
	}
	return StateMarker{Name: name, Dir: labels[StateDirLabel], UID: uid, Token: labels[StateTokenLabel]}
}

func sameLabels(live, want map[string]string) bool {
	for k, v := range want {
		if live[k] != v {
			return false
		}
	}
	return true
}

// StateMarkerEngine lists and leaves state markers.
type StateMarkerEngine interface {
	StateMarkers(ctx context.Context) ([]StateMarker, error)
	// EnsureStateMarker creates the marker, or replaces one of the same name
	// that names the folder differently. It refuses a volume of that name that
	// is not a marker.
	EnsureStateMarker(ctx context.Context, marker StateMarker) error
}

func sortMarkers(markers []StateMarker) []StateMarker {
	sort.Slice(markers, func(i, j int) bool { return markers[i].Name < markers[j].Name })
	return markers
}

func (d *DockerEngine) StateMarkers(ctx context.Context) ([]StateMarker, error) {
	resp, err := d.cli.VolumeList(ctx, volumetypes.ListOptions{Filters: filters.NewArgs(filters.Arg("label", StateMarkerLabel))})
	if err != nil {
		return nil, err
	}
	markers := make([]StateMarker, 0, len(resp.Volumes))
	for _, v := range resp.Volumes {
		if v != nil {
			markers = append(markers, markerOf(v.Name, v.Labels))
		}
	}
	return sortMarkers(markers), nil
}

func (d *DockerEngine) EnsureStateMarker(ctx context.Context, m StateMarker) error {
	want := m.labels()
	live, err := d.cli.VolumeInspect(ctx, m.Name)
	switch {
	case err == nil && sameLabels(live.Labels, want):
		return nil
	case err == nil && live.Labels[StateMarkerLabel] == "":
		return fmt.Errorf("volume %s exists and is not a Dill state marker", m.Name)
	case err == nil:
		if err := d.cli.VolumeRemove(ctx, m.Name, false); err != nil && !client.IsErrNotFound(err) {
			return fmt.Errorf("replace state marker %s: %w", m.Name, err)
		}
	case !client.IsErrNotFound(err):
		return err
	}
	_, err = d.cli.VolumeCreate(ctx, volumetypes.CreateOptions{Name: m.Name, Labels: want})
	return err
}

func (p *PodmanEngine) StateMarkers(ctx context.Context) ([]StateMarker, error) {
	reports, err := podmanvolumes.List(p.operationContext(ctx), new(podmanvolumes.ListOptions).WithFilters(map[string][]string{"label": {StateMarkerLabel}}))
	if err != nil {
		return nil, err
	}
	markers := make([]StateMarker, 0, len(reports))
	for _, r := range reports {
		if r != nil {
			markers = append(markers, markerOf(r.Name, r.Labels))
		}
	}
	return sortMarkers(markers), nil
}

func (p *PodmanEngine) EnsureStateMarker(ctx context.Context, m StateMarker) error {
	ctx = p.operationContext(ctx)
	want := m.labels()
	live, err := podmanvolumes.Inspect(ctx, m.Name, nil)
	switch {
	case err == nil && live != nil && sameLabels(live.Labels, want):
		return nil
	case err == nil && (live == nil || live.Labels[StateMarkerLabel] == ""):
		return fmt.Errorf("volume %s exists and is not a Dill state marker", m.Name)
	case err == nil:
		if err := podmanvolumes.Remove(ctx, m.Name, nil); err != nil && !podmanNotFound(err) {
			return fmt.Errorf("replace state marker %s: %w", m.Name, err)
		}
	case !podmanNotFound(err):
		return err
	}
	_, err = podmanvolumes.Create(ctx, entitiesTypes.VolumeCreateOptions{Name: m.Name, Labels: want}, nil)
	return err
}
