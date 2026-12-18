package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"time"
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

type beforeStartKey struct{}

// WithBeforeStart makes StartService call f with the ID of the container it
// has created, before it starts it. An error from f is a failed start: the
// container is removed as after any failed start, unless it holds data, and
// nothing runs.
func WithBeforeStart(ctx context.Context, f func(ctx context.Context, id string) error) context.Context {
	return context.WithValue(ctx, beforeStartKey{}, f)
}

// beforeStart runs the check WithBeforeStart set, if there is one.
func beforeStart(ctx context.Context, id string) error {
	if f, ok := ctx.Value(beforeStartKey{}).(func(context.Context, string) error); ok {
		return f(ctx, id)
	}
	return nil
}
