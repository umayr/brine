package web

// What a run's step does with a stack that is started by hand: the stack's own
// plan and apply, without its review page.

import (
	"context"

	"github.com/umayr/brine/internal/hostdeploy"
)

// PlanRunStep plans an update or restart of a stack as its page would, and
// saves it to be applied by ApplyRunStep. An update pulls the images first, and
// rolls back where the host can; it deletes no snapshot and removes no service.
// What would need a person's word on the stack's page is refused.
func (h *Handler) PlanRunStep(ctx context.Context, name, actor, action string) (UpdateReview, error) {
	var out UpdateReview
	var rec *hostdeploy.Record
	if action == hostdeploy.ActionUpdate {
		in, pulls, probe, err := h.updateDiscover(ctx, name, actor, nil)
		if err != nil {
			return out, err
		}
		if err := probe.ConfirmTakeOver(ctx); err != nil {
			return out, err
		}
		chooseRollback(&in, "")
		if rec, err = h.updatePlan(ctx, in, pulls, nil, func(string) {}); err != nil {
			return out, err
		}
		out.Pulls = pulls
	} else {
		in, err := h.automateInput(ctx, name, actor, action, "", nil)
		if err != nil {
			return out, err
		}
		if rec, err = h.hostDeploy.Plan(ctx, in); err != nil {
			return out, err
		}
	}
	err := rec.ConfirmTakeOver(ctx)
	if err == nil && rec.Fallback != "" {
		err = &hostdeploy.FallbackError{Fallback: rec.Fallback}
	}
	if err != nil {
		_ = h.hostDeploy.Discard(name, rec.RequestID)
		return out, err
	}
	out.Record, out.Unsettled = rec, h.unsettled(name)
	return out, nil
}

// ApplyRunStep sends what PlanRunStep saved, unless the stack's files or secret
// bindings changed since, and waits for the answer.
func (h *Handler) ApplyRunStep(ctx context.Context, name, actor, action, requestID string) (hostdeploy.AutomateResult, error) {
	var none hostdeploy.AutomateResult
	in, err := h.automateInput(ctx, name, actor, action, "", nil)
	if err != nil {
		return none, err
	}
	rec, err := h.hostDeploy.Store.Load(name, requestID)
	if err != nil {
		return none, err
	}
	if err := h.hostDeploy.StillOfStack(ctx, rec); err != nil {
		return none, err
	}
	return h.hostDeploy.ApplyReviewed(ctx, in, requestID)
}
