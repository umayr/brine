package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/umayr/brine/dill/internal/config"
)

const failedStartCleanupTimeout = 60 * time.Second

// CleanupError is a failed removal of a container that did not start.
type CleanupError struct{ Err error }

func (e *CleanupError) Error() string { return e.Err.Error() }
func (e *CleanupError) Unwrap() error { return e.Err }

// startCreated removes only the ID returned by a successful create if starting
// fails. Cleanup uses an independent deadline even if deployment is canceled.
func startCreated(ctx, cleanupBase context.Context, name, containerName, id string, start func() error, remove func(context.Context, string) error) error {
	if id == "" {
		return errors.Join(fmt.Errorf("create %s returned an empty ID; outcome unknown and container %q may be retained", name, containerName), ctx.Err())
	}
	err := ctx.Err()
	if err == nil {
		err = start()
	}
	if err == nil {
		return nil
	}
	if isPortConflict(err) {
		err = fmt.Errorf("port conflict: another process is bound to one of the requested host ports (%w)", err)
	} else {
		err = fmt.Errorf("start %s: %w", name, err)
	}
	if remove == nil { // prepared updates retain evidence; never compensate
		return fmt.Errorf("created container retained after unsuccessful start: %w", err)
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(cleanupBase), failedStartCleanupTimeout)
	defer cancel()
	if cleanupErr := remove(cleanupCtx, id); cleanupErr != nil {
		return errors.Join(err, &CleanupError{fmt.Errorf("remove failed-start container %s: %w", id, cleanupErr)})
	}
	return err
}

// StartOptions is what a container is started with that its service's settings
// do not say.
type StartOptions struct {
	Files     *config.SecretFiles // those of a service that declares secrets
	Privilege Privilege
	// BeforeStart is called with the ID of the created container before it is
	// started. An error from it is a failed start: the container is removed as
	// after any failed start, unless it holds data, and nothing runs.
	BeforeStart func(ctx context.Context, id string) error
}

func (o StartOptions) beforeStart(ctx context.Context, id string) error {
	if o.BeforeStart == nil {
		return nil
	}
	return o.BeforeStart(ctx, id)
}
