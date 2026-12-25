package web

// What a run's step that is started by hand, and the API, do with a stack: the
// stack's own plan and apply, without its review page.

import (
	"context"

	"github.com/umayr/brine/internal/hostdeploy"
)

// PlanRunStep plans a deploy, update or restart of a stack as its page would, and
// saves it to be applied by ApplyRunStep. An update pulls the images first. It
// rolls back where the host can, deletes no snapshot and removes no service.
// What would need a person's word on the stack's page is refused.
func (h *Handler) PlanRunStep(ctx context.Context, name, actor string, action hostdeploy.Action) (UpdateReview, error) {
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
		in.Rollback = hostdeploy.IfSupported
		if rec, err = h.updatePlan(ctx, in, pulls, nil, func(string) {}); err != nil {
			return out, err
		}
		out.Pulls = pulls
	} else {
		in, _, err := h.deploys.Input(ctx, name, actor, action, "", nil)
		if err != nil {
			return out, err
		}
		if action == hostdeploy.ActionUp {
			in.Rollback = hostdeploy.IfSupported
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
	out.Record, out.Unsettled = rec, h.deploys.Unsettled(name)
	return out, nil
}

// ApplyRunStep sends what PlanRunStep saved, unless the stack's files or secret
// bindings changed since, and waits for the answer.
func (h *Handler) ApplyRunStep(ctx context.Context, name, actor string, action hostdeploy.Action, requestID string) (hostdeploy.AutomateResult, error) {
	rec, err := h.hostDeploy.Store.Load(name, requestID)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	return h.applyPlanned(ctx, rec, actor, action, false)
}

// SendPlanned is ApplyRunStep for the plan of a deploy or update, and returns
// once it is sent.
func (h *Handler) SendPlanned(ctx context.Context, name, actor, requestID string) (hostdeploy.AutomateResult, error) {
	rec, err := h.hostDeploy.Store.Load(name, requestID)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	action := rec.ActionName()
	if action != hostdeploy.ActionUp && action != hostdeploy.ActionUpdate {
		return hostdeploy.AutomateResult{}, hostdeploy.ErrNotReviewed
	}
	return h.applyPlanned(ctx, rec, actor, action, true)
}

func (h *Handler) applyPlanned(ctx context.Context, rec *hostdeploy.Record, actor string, action hostdeploy.Action, sentOnly bool) (hostdeploy.AutomateResult, error) {
	in, _, err := h.deploys.Input(ctx, rec.Stack, actor, action, "", nil)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	if err := h.hostDeploy.StillOfStack(ctx, rec); err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	in.SentOnly = sentOnly
	return h.hostDeploy.ApplyReviewed(ctx, in, rec.RequestID)
}
