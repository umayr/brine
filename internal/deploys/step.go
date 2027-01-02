package deploys

// What a run's step that is started by hand, and the API, do with a stack: the
// stack's own plan and apply, without its review page.

import (
	"context"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// PlanStep plans a deploy, update or restart of a stack as its page would, and
// saves it to be applied by ApplyStep. An update pulls the images first. It
// rolls back where the host and the recipe allow it, and the record says when it
// does not; it deletes no snapshot and removes no service. What would need a
// person's word on the stack's page is refused.
func (s *Service) PlanStep(ctx context.Context, id store.StackID, by string, action hostdeploy.Action) (UpdateReview, error) {
	out, err := s.planStep(ctx, id, by, action)
	if err == nil && out.Record.Fallback != "" {
		s.Discard(id, out.Record.RequestID)
		err = &hostdeploy.FallbackError{Fallback: out.Record.Fallback}
	}
	return out, err
}

func (s *Service) planStep(ctx context.Context, id store.StackID, by string, action hostdeploy.Action) (UpdateReview, error) {
	if action == hostdeploy.ActionUpdate {
		u, err := s.Discover(ctx, id, by, nil)
		if err != nil {
			return UpdateReview{}, err
		}
		u.In.Rollback = hostdeploy.IfSupported
		return s.reviewUpdate(ctx, u, nil)
	}
	in, _, err := s.input(ctx, id, hostdeploy.PlanInput{Actor: by, Action: action})
	if err != nil {
		return UpdateReview{}, err
	}
	if action == hostdeploy.ActionUp {
		in.Rollback = hostdeploy.IfSupported
	}
	rec, err := s.planSeen(ctx, in)
	if err != nil {
		return UpdateReview{}, err
	}
	return s.review(rec, hostdeploy.UpdatePulls{}, nil)
}

// planSeen is the plan of in for someone who reads it before it is applied. Dill
// refuses to roll back some recipes: where the rollback was Brine's own choice,
// the plan is then made without one, which its record says. A refusal that stays
// without it was not over the rollback, so the first one stands. What is sent
// with nobody to read it goes by the stack's setting instead: see unattended.
func (s *Service) planSeen(ctx context.Context, in hostdeploy.PlanInput) (*hostdeploy.Record, error) {
	rec, err := s.Requests.Plan(ctx, in)
	if in.Rollback == hostdeploy.IfSupported && hostdeploy.ReasonOf(err) == hostdeploy.ReasonUnsupported {
		in.Rollback = hostdeploy.Never
		if without, second := s.Requests.Plan(ctx, in); second == nil {
			return without, nil
		}
	}
	return rec, err
}

// PlanStart plans a start of a stack, or of the services named and no others,
// and saves it to be applied by ApplyStep.
func (s *Service) PlanStart(ctx context.Context, id store.StackID, by string, services, notStopped []string) (*hostdeploy.Record, error) {
	in, _, err := s.input(ctx, id, hostdeploy.PlanInput{Actor: by, Action: hostdeploy.ActionStart, Services: services, NoDeps: len(services) > 0, NotStopped: notStopped})
	if err != nil {
		return nil, err
	}
	return s.Requests.Plan(ctx, in)
}

// ApplyStep sends what PlanStep saved, unless the stack's files or secret
// bindings changed since, and waits for the answer.
func (s *Service) ApplyStep(ctx context.Context, id store.StackID, by string, action hostdeploy.Action, requestID string) (hostdeploy.AutomateResult, error) {
	rec, err := s.Requests.Store.Load(id, requestID)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	return s.applyPlanned(ctx, rec, by, action, false)
}

// SendPlanned is ApplyStep for the plan of a deploy or update, and returns once
// it is sent.
func (s *Service) SendPlanned(ctx context.Context, id store.StackID, by, requestID string) (hostdeploy.AutomateResult, error) {
	rec, err := s.Requests.Store.Load(id, requestID)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	action := rec.ActionName()
	if action != hostdeploy.ActionUp && action != hostdeploy.ActionUpdate {
		return hostdeploy.AutomateResult{}, hostdeploy.ErrNotReviewed
	}
	return s.applyPlanned(ctx, rec, by, action, true)
}

func (s *Service) applyPlanned(ctx context.Context, rec *hostdeploy.Record, by string, action hostdeploy.Action, sentOnly bool) (hostdeploy.AutomateResult, error) {
	in, _, err := s.input(ctx, rec.StackID, hostdeploy.PlanInput{Actor: by, Action: action})
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	if err := s.Requests.StillOfStack(ctx, rec); err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	in.SentOnly = sentOnly
	return s.Requests.ApplyReviewed(ctx, in, rec.RequestID)
}
