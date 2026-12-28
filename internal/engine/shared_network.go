package engine

import (
	"context"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

// A container can share another one's network. It joins it when it is started,
// so it cannot start while that one does not run, and it is left without any
// network when that one is started again.

// The values of ContainerInfo.CutOff.
const (
	// CutOffOwnerDown is one whose network is shared that does not run.
	CutOffOwnerDown = "owner_down"
	// CutOffDue is one that runs: a start or restart reaches its network.
	CutOffDue = "due"
)

// networkTimeout bounds what one list reads for containers that share a network.
const networkTimeout = 5 * time.Second

// ownNetwork is the mode kept for a container that is known to share none.
const ownNetwork = "own"

// readNetworks sets NetworkOf and CutOff on the listed containers. modes are
// their network modes as the list said them, which Podman's does not. A stack
// whose containers have networks of their own costs no read here on Docker, and
// on Podman at most one for each new container.
func (e *DockerEngine) readNetworks(ctx context.Context, rows []ContainerInfo, modes []string) {
	ctx, cancel := context.WithTimeout(ctx, networkTimeout)
	defer cancel()
	e.fillModes(ctx, rows, modes)
	byRef := map[string]*ContainerInfo{}
	for i := range rows {
		byRef[rows[i].ID], byRef[rows[i].Name] = &rows[i], &rows[i]
	}
	var reads errgroup.Group
	reads.SetLimit(killedReaders)
	for i := range rows {
		ref, shares := strings.CutPrefix(modes[i], "container:")
		if !shares {
			continue
		}
		c, owner := &rows[i], byRef[ref]
		c.NetworkOf = ref
		if owner != nil {
			c.NetworkOf = owner.ID
		}
		reads.Go(func() error {
			c.CutOff = e.cutOff(ctx, c.ID, c.State, owner)
			return nil
		})
	}
	_ = reads.Wait()
}

// fillModes asks for the mode of each container the list gave none for. A
// container keeps its mode for as long as it exists, so it is asked once.
func (e *DockerEngine) fillModes(ctx context.Context, rows []ContainerInfo, modes []string) {
	listed := map[string]bool{}
	var ask []int
	e.modesMu.Lock()
	for i := range rows {
		listed[rows[i].ID] = true
		if modes[i] == "" {
			if modes[i] = e.modes[rows[i].ID]; modes[i] == "" {
				ask = append(ask, i)
			}
		}
	}
	for id := range e.modes {
		if !listed[id] {
			delete(e.modes, id)
		}
	}
	e.modesMu.Unlock()
	var reads errgroup.Group
	reads.SetLimit(killedReaders)
	for _, i := range ask {
		reads.Go(func() error {
			got, err := e.cli.ContainerInspect(ctx, rows[i].ID)
			if err != nil || got.ContainerJSONBase == nil || got.HostConfig == nil {
				return nil // asked again with the next list
			}
			modes[i] = string(got.HostConfig.NetworkMode)
			e.keepMode(rows[i].ID, modes[i])
			return nil
		})
	}
	_ = reads.Wait()
}

func (e *DockerEngine) keepMode(id, mode string) {
	e.modesMu.Lock()
	defer e.modesMu.Unlock()
	if e.modes == nil {
		e.modes = map[string]string{}
	}
	e.modes[id] = mode
	if mode == "" {
		e.modes[id] = ownNetwork
	}
}

// cutOff reads what a container, which shares owner's network, has lost of it.
// owner is nil when there is none. What cannot be read is not said to be lost.
func (e *DockerEngine) cutOff(ctx context.Context, id, state string, owner *ContainerInfo) string {
	runs := owner != nil && owner.State == "running"
	due := CutOffOwnerDown
	if runs {
		due = CutOffDue
	}
	switch state {
	case "running":
		if !runs {
			return CutOffOwnerDown
		}
		// It could not start before its owner did: one that is older joined
		// the network of an earlier start.
		own, ownOK := e.startedAt(ctx, id)
		its, itsOK := e.startedAt(ctx, owner.ID)
		if ownOK && itsOK && its.After(own) {
			return CutOffDue
		}
	case "exited", "created":
		got, err := e.cli.ContainerInspect(ctx, id)
		if err == nil && got.ContainerJSONBase != nil && got.State != nil && ownerWasDown(got.State.Error) {
			return due
		}
	}
	return ""
}

func (e *DockerEngine) startedAt(ctx context.Context, id string) (time.Time, bool) {
	got, err := e.cli.ContainerInspect(ctx, id)
	if err != nil || got.ContainerJSONBase == nil || got.State == nil {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, got.State.StartedAt)
	return at, err == nil && !at.IsZero()
}

// ownerWasDown reports whether a start failed because the container whose
// network is shared did not run. Docker says so. Podman says only that what the
// container depends on did not start, which for one that shares a network and
// is Dill's is that one.
func ownerWasDown(startError string) bool {
	said := strings.ToLower(startError)
	return strings.Contains(said, "cannot join network") || strings.Contains(said, "starting some containers")
}
