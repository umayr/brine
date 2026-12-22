package orchestrator

import (
	"errors"
	"fmt"
)

// ErrConditionFailed reports an observed application failure, not an engine,
// ownership, or transport error. Only this class may release a soft edge.
var ErrConditionFailed = errors.New("application condition failed")

// exitedForGood reports a container that has exited and that its own restart
// policy will not start again, from the state and policy the engine reports.
// A non-zero exit under on-failure is left to the crash-loop check: a used-up
// retry limit means the engine already restarted the container.
func exitedForGood(name, status, policy string, exitCode int) error {
	if status != "exited" && status != "dead" {
		return nil
	}
	switch {
	case policy == "" || policy == "no":
		policy = "no"
	case policy == "on-failure" && exitCode == 0:
	default:
		return nil
	}
	return fmt.Errorf("%w: container %s exited with status %d and restart policy %q will not start it again; "+
		"run one-shot work as a job, or depend on it with the \"completed\" condition", ErrConditionFailed, name, exitCode, policy)
}
