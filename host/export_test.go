package host

import "context"

// SetApplyHook makes Apply call f at its named points, for tests.
func SetApplyHook(f func(point string)) { applyHook = f }

// HoldSecrets takes a stack's secrets lock as a file writer does.
func (h *Host) HoldSecrets(stack string) (func(), error) { return h.state.LockSecrets(stack) }

// HoldQualified takes the locks of the qualified operation journal.
func (h *Host) HoldQualified(ctx context.Context, daemonID, stack string) (func(), error) {
	return h.state.HoldQualified(ctx, daemonID, stack, nil)
}
