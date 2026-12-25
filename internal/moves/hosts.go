package moves

import (
	"context"
	"slices"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

// blocks reports whether a host starts nothing of the stack for this state.
func blocks(state *agentapi.MoveState) bool {
	return state.GetState() != "" && state.GetState() != "finished" && state.GetState() != "cancelled"
}

// HostState is a host's record of the stack's last move, or nil.
func (s *Service) HostState(ctx context.Context, stack, host string) (_ *agentapi.MoveState, err error) {
	defer func() { err = on(host, err) }()
	ctx, cancel := context.WithTimeout(ctx, agentapi.MoveStall)
	defer cancel()
	c, err := s.work.Client(host)
	if err != nil {
		return nil, err
	}
	answer, err := c.MoveStatus(ctx, &agentapi.MoveStatusRequest{Stack: stack})
	if err != nil {
		return nil, err
	}
	s.well(stack)
	if ref := answer.GetAnswer().GetRefusal(); ref.GetReason() == "not_found" {
		return nil, nil
	}
	if answer.GetAnswer().GetState() == nil {
		return nil, &hostdeploy.Refused{Refusal: answer.GetAnswer().GetRefusal()}
	}
	return answer.GetAnswer().GetState(), nil
}

// status is a host's record of the move with one of these IDs, or nil. Another
// one's mark is a reason to stop.
func (s *Service) status(ctx context.Context, host, stack string, ids ...string) (_ *agentapi.MoveState, err error) {
	defer func() { err = on(host, err) }()
	state, err := s.HostState(ctx, stack, host)
	if err != nil || slices.Contains(ids, state.GetMoveId()) {
		return state, err
	}
	if blocks(state) {
		return nil, &Reason{Code: "stack_moving", Detail: "it has the mark of another move of this stack, with " + state.GetOtherHost()}
	}
	return nil, nil
}

func (s *Service) marks(ctx context.Context, m Move) (from, to *agentapi.MoveState, err error) {
	if from, err = s.status(ctx, m.From.ID, m.Stack, m.ID); err == nil {
		to, err = s.status(ctx, m.To.ID, m.Stack, m.ID)
	}
	return from, to, err
}

func (s *Service) markOn(ctx context.Context, host string, in *agentapi.MarkMoveRequest) (_ *agentapi.MoveState, err error) {
	defer func() { err = on(host, err) }()
	ctx, cancel := context.WithTimeout(ctx, agentapi.MoveStall)
	defer cancel()
	c, err := s.work.Client(host)
	if err != nil {
		return nil, err
	}
	answer, err := c.MarkMove(ctx, in)
	if err != nil {
		return nil, err
	}
	return stateOf(answer.GetAnswer(), in.GetMoveId(), "marked")
}

// unmark ends a move's mark on a host. One that has none of it is as asked.
func (s *Service) unmark(ctx context.Context, host, stack, id string) (err error) {
	defer func() { err = on(host, err) }()
	ctx, cancel := context.WithTimeout(ctx, agentapi.MoveStall)
	defer cancel()
	c, err := s.work.Client(host)
	if err != nil {
		return err
	}
	answer, err := c.CancelMove(ctx, &agentapi.CancelMoveRequest{Stack: stack, MoveId: id})
	if err != nil {
		return err
	}
	if answer.GetAnswer().GetRefusal().GetReason() == "not_found" {
		return nil
	}
	_, err = stateOf(answer.GetAnswer(), id, "cancelled")
	return err
}

// stateOf is the state in an answer, which has to be the one the call is for.
func stateOf(answer *agentapi.MoveAnswer, id, want string) (*agentapi.MoveState, error) {
	state := answer.GetState()
	if state == nil {
		return nil, &hostdeploy.Refused{Refusal: answer.GetRefusal()}
	}
	if state.GetMoveId() != id || state.GetState() != want {
		return nil, &Reason{Code: "answer_unexpected", Detail: "it answered that the move is " + state.GetState() + " there, not " + want}
	}
	return state, nil
}

// called is the host's name as the other host keeps it, at most 100 bytes.
func called(h Host) string {
	out := []rune{}
	size := 0
	for _, r := range h.Name {
		if size += len(string(r)); size > 100 {
			break
		}
		if r >= ' ' {
			out = append(out, r)
		}
	}
	return string(out)
}
