package host

import (
	"context"

	"github.com/umayr/dill/internal/orchestrator"
)

// SetApplyHook makes Apply call f at its named points, for tests.
func SetApplyHook(f func(point string)) { applyHook = f }

// HoldSecrets takes a stack's secrets lock as a file writer does.
func (h *Host) HoldSecrets(stack string) (func(), error) { return h.state.LockSecrets(stack) }

// HoldQualified takes the locks of the qualified operation journal.
func (h *Host) HoldQualified(ctx context.Context, daemonID, stack string) (func(), error) {
	return h.state.HoldQualified(ctx, daemonID, stack, nil)
}

// RemovalDigest plans a stop, down or teardown against engine, as Plan and
// Apply read it, and returns the plan's digest.
func (h *Host) RemovalDigest(ctx context.Context, request Request, engine orchestrator.Engine) (string, error) {
	ev, err := h.evaluateRemoval(ctx, request)
	if err != nil {
		return "", err
	}
	found, err := h.observeRemoval(ctx, ev, engine, "DAEMON:ONE")
	if err != nil {
		return "", err
	}
	return found.plan.Digest, nil
}
