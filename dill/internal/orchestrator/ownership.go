package orchestrator

import (
	"errors"
	"fmt"
	"strings"
)

// ErrOwnershipConflict means a container name is occupied by a container that
// does not belong to the expected Dill stack and service.
var ErrOwnershipConflict = errors.New("container ownership conflict")

// ErrImageKept means the engine refused to remove an image because something
// still needs it: a container of another stack uses it, another tag or child
// image refers to it. The image is kept, which is the engine's answer, not a
// failure of the removal that was asked.
var ErrImageKept = errors.New("image retained by the engine")

// ErrStillWriting marks a failure after which something may still be writing a
// service's data, so the service must not be started.
var ErrStillWriting = errors.New("a writer could not be confirmed stopped")

// CheckOwnership rejects implicit adoption of existing containers by name.
func CheckOwnership(name, stack, service string, live *LiveConfig) error {
	if live != nil && live.SystemLabels["dill.managed"] == "true" &&
		live.SystemLabels["dill.stack"] == stack &&
		live.SystemLabels["dill.service"] == service && service != "" {
		return nil
	}
	// Removing such a container does not help: its unit makes it again.
	// podman-compose names a unit on every container, installed or not.
	if live != nil {
		if unit := live.UserLabels[systemdUnitLabel]; unit != "" && !strings.HasPrefix(unit, "podman-compose@") {
			return fmt.Errorf("%w: %q is run by systemd unit %q; stop that unit on the host and move its file away, or systemd starts it again", ErrOwnershipConflict, name, unit)
		}
	}
	return fmt.Errorf("%w: %q is not managed by stack %q, service %q; choose a different container name or explicitly remove the conflicting container", ErrOwnershipConflict, name, stack, service)
}
