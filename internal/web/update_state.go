package web

// An update that nobody pressed on the stack's page, by a run, a rule, a schedule
// or a webhook, leaves a stopped stack stopped.

import (
	"context"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// leaveStopped refuses an unattended update of a stack that is not to be updated.
func (h *Handler) leaveStopped(ctx context.Context, st *store.Stack) error {
	switch why, _ := h.deploys.UpdateState(ctx, st); why {
	case deploys.StackNotRead:
		return ruleStop("host_unavailable")
	case deploys.StackStopped, deploys.StackNoContainers:
		return ruleStop(webhooks.ReasonStackStopped)
	}
	return nil
}
