// Package core is what the CLI and the host library both do with a stack: deploy,
// remove, restore, run jobs and report. It must not read a recipe or arguments,
// choose the stack or endpoint, or take the stack's lock: its caller has done
// so. Start at Deploy, whose phases are named in deploy.go, and ReviewRemoval.
package core

import (
	"context"
	"errors"
	"fmt"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// ContainerStatus is the engine's description of a container.
type ContainerStatus = orchestrator.ContainerStatus

// StatusSource is the read-only engine capability needed by Status.
type StatusSource interface {
	ListStack(context.Context, string) ([]string, error)
	ServiceStatus(context.Context, string) (*ContainerStatus, error)
}

// StatusResult is a snapshot of the containers belonging to a stack.
type StatusResult struct {
	Stack      string             `json:"stack"`
	Engine     string             `json:"engine"`
	ConfigFile string             `json:"config_file"`
	Services   int                `json:"services"`
	Containers []*ContainerStatus `json:"containers"`
}

// Status lists a stack and inspects each container. As with the CLI, an
// individual inspection failure is represented in the result rather than
// aborting the whole snapshot, except for context cancellation or deadline.
// A listing failure aborts the operation.
func Status(ctx context.Context, source StatusSource, stack, engine, configFile string, services int) (StatusResult, error) {
	if err := ctx.Err(); err != nil {
		return StatusResult{}, err
	}
	names, err := source.ListStack(ctx, stack)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return StatusResult{}, ctxErr
	}
	if err != nil {
		return StatusResult{}, fmt.Errorf("listing stack: %w", err)
	}
	out := StatusResult{Stack: stack, Engine: engine, ConfigFile: configFile, Services: services, Containers: []*ContainerStatus{}}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return StatusResult{}, err
		}
		cs, err := source.ServiceStatus(ctx, name)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return StatusResult{}, ctxErr
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return StatusResult{}, err
		}
		if err != nil {
			cs = &ContainerStatus{Name: name, State: "error", Status: err.Error()}
		}
		out.Containers = append(out.Containers, cs)
	}
	if err := ctx.Err(); err != nil {
		return StatusResult{}, err
	}
	return out, nil
}
