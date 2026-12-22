package orchestrator

import (
	"context"
	"errors"
	"strings"

	"github.com/containers/podman/v5/pkg/bindings/containers"
)

// An update that can be rolled back renames the container it replaces instead
// of removing it. Labels cannot be changed on an existing container, so the
// name says what it is, and whether it was running when it was replaced: a
// finished one-shot service must not run again when it is put back.
const (
	previousRunning = ".dill-previous"
	previousStopped = ".dill-previous-stopped"
)

// ErrInterruptedUpdate means a stack has a container that an update set aside
// and neither removed nor put back.
var ErrInterruptedUpdate = errors.New("an update that can be rolled back is running or was interrupted")

// RenameEngine is the capability an update that can be rolled back needs.
type RenameEngine interface {
	// RenameContainer gives the container with this ID another name.
	RenameContainer(ctx context.Context, id, name string) error
}

// PreviousName is the name a replaced container has while it is set aside.
func PreviousName(name string, running bool) string {
	if running {
		return name + previousRunning
	}
	return name + previousStopped
}

// ParsePreviousName returns the original name of a container that was set
// aside, and whether it was running. ok is false for any other name.
func ParsePreviousName(name string) (original string, running, ok bool) {
	if original, ok = strings.CutSuffix(name, previousStopped); ok && original != "" {
		return original, false, true
	}
	if original, ok = strings.CutSuffix(name, previousRunning); ok && original != "" {
		return original, true, true
	}
	return "", false, false
}

func (d *DockerEngine) RenameContainer(ctx context.Context, id, name string) error {
	return d.cli.ContainerRename(ctx, id, name)
}

func (p *PodmanEngine) RenameContainer(ctx context.Context, id, name string) error {
	return containers.Rename(p.operationContext(ctx), id, new(containers.RenameOptions).WithName(name))
}
