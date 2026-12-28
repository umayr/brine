package hostdeploy

import (
	"context"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/store"
)

// Moving a stack with its data: what package moves asks of this service, and
// the hold that keeps everything else away from the stack meanwhile.

var (
	// ErrStackMoving refuses a request for a stack that is being moved.
	ErrStackMoving = Named("stack_moving", NewNotSent("the stack is being moved to another host, and nothing else is done with it until that has ended; open its move"))
	// ErrMoveUnread refuses it while the record of its move cannot be read.
	ErrMoveUnread = Named("move_unreadable", NewNotSent("whether the stack is being moved cannot be read, so nothing is done with it"))
)

type moveKey struct{}

// ForMove marks the calls that a stack's own move makes, which its hold lets
// through.
func ForMove(ctx context.Context) context.Context { return context.WithValue(ctx, moveKey{}, true) }

// NotMoving refuses a call for a stack that is being moved. It is asked under
// the stack's lock, so that a move that has begun is always seen.
func (s *Service) NotMoving(ctx context.Context, stack store.StackID) error {
	if ctx.Value(moveKey{}) != nil {
		return nil
	}
	return s.Moving(stack)
}

// SurveyMove has the stack's host say what a move of in's project would copy
// and what stands against it. measuring is told what is being read.
func (s *Service) SurveyMove(ctx context.Context, in PlanInput, measuring func(*agentapi.MoveItem)) (*agentapi.MoveSurvey, error) {
	if err := s.named(&in); err != nil {
		return nil, err
	}
	client, recipe, err := s.moveRecipe(ctx, in)
	if err != nil {
		return nil, err
	}
	stream, err := client.SurveyMove(ctx, &agentapi.SurveyMoveRequest{Stack: in.name, Recipe: recipe})
	if err != nil {
		return nil, err
	}
	for {
		m, err := stream.Recv()
		switch {
		case err != nil: // an end without a survey says nothing
			return nil, err
		case m.GetRefusal() != nil:
			return nil, &Refused{Refusal: m.GetRefusal()}
		case m.GetSurvey() != nil:
			return m.GetSurvey(), nil
		case m.GetMeasuring() != nil:
			measuring(m.GetMeasuring())
		}
	}
}

// CheckMoveTarget has in.Host, the new host, judge the survey of the old one.
func (s *Service) CheckMoveTarget(ctx context.Context, in PlanInput, survey *agentapi.MoveSurvey) (*agentapi.MoveTarget, error) {
	if err := s.named(&in); err != nil {
		return nil, err
	}
	client, recipe, err := s.moveRecipe(ctx, in)
	if err != nil {
		return nil, err
	}
	answer, err := client.CheckMoveTarget(ctx, &agentapi.CheckMoveTargetRequest{Stack: in.name, Recipe: recipe, Source: survey})
	if err != nil {
		return nil, err
	}
	if answer.GetTarget() == nil {
		return nil, &Refused{Refusal: answer.GetRefusal()}
	}
	return answer.GetTarget(), nil
}

// moveRecipe uploads the project to in.Host for a survey or its check.
func (s *Service) moveRecipe(ctx context.Context, in PlanInput) (agentapi.HostServiceClient, *agentapi.DeployRecipe, error) {
	client, _, err := s.describe(ctx, in.Host)
	if err != nil {
		return nil, nil, err
	}
	upload, err := s.planUpload(ctx, client, in)
	if err != nil {
		return nil, nil, err
	}
	return client, &agentapi.DeployRecipe{SnapshotId: upload.GetSnapshotId(), Entrypoint: in.Entrypoint, Variables: in.Variables}, nil
}

// NeverDeployed reports whether Brine has no record of having deployed the stack
// on a paired host, whose containers it then takes down only with a person.
func (s *Service) NeverDeployed(stack store.StackID, host string) (bool, error) {
	if host == LocalHost {
		return false, nil
	}
	born, err := s.known(stack)
	if err != nil {
		return false, err
	}
	deployed, err := s.Store.Deployed(stack, host, born)
	return !deployed, err
}
