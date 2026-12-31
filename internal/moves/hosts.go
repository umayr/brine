package moves

import (
	"context"
	"errors"
	"slices"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// blocks reports whether a host starts nothing of the stack for this state.
func blocks(state *agentapi.MoveState) bool {
	return state.GetState() != "" && state.GetState() != host.MoveFinished && state.GetState() != host.MoveCancelled
}

// over reports whether the new host has finished the move, or began to.
func over(state *agentapi.MoveState) bool {
	return state.GetState() == host.MoveFinished || state.GetState() == host.MoveFinishing
}

type answered interface{ GetAnswer() *agentapi.MoveAnswer }

// ask makes one short call to a host, after which the move has to be in the state
// want there.
func (s *Service) ask(ctx context.Context, id, move, want string, call func(context.Context, agentapi.HostServiceClient) (answered, error)) error {
	ctx, cancel := context.WithTimeout(ctx, agentapi.MoveStall)
	defer cancel()
	c, err := s.work.Client(id)
	if err != nil {
		return on(id, err)
	}
	out, err := call(ctx, c)
	if err == nil {
		err = stateOf(out.GetAnswer(), move, want)
	}
	return on(id, err)
}

// HostState is a host's record of the stack's last move, or nil.
func (s *Service) HostState(ctx context.Context, stack store.StackID, name, id string) (_ *agentapi.MoveState, err error) {
	defer func() { err = on(id, err) }()
	ctx, cancel := context.WithTimeout(ctx, agentapi.MoveStall)
	defer cancel()
	c, err := s.work.Client(id)
	if err != nil {
		return nil, err
	}
	answer, err := c.MoveStatus(ctx, &agentapi.MoveStatusRequest{Stack: name})
	if err != nil {
		return nil, err
	}
	s.well(stack)
	state, refusal := answer.GetAnswer().GetState(), answer.GetAnswer().GetRefusal()
	if state == nil && refusal.GetReason() != "not_found" {
		return nil, &hostdeploy.Refused{Refusal: refusal}
	}
	return state, nil
}

// status is a host's record of the move with one of these IDs, or nil. Another
// one's mark is a reason to stop.
func (s *Service) status(ctx context.Context, host string, m Move, ids ...string) (_ *agentapi.MoveState, err error) {
	defer func() { err = on(host, err) }()
	state, err := s.HostState(ctx, m.Stack, m.Name, host)
	if err != nil || slices.Contains(ids, state.GetMoveId()) {
		return state, err
	}
	if blocks(state) {
		return nil, &Reason{Code: "stack_moving", Detail: "it has the mark of another move of this stack, with " + state.GetOtherHost()}
	}
	return nil, nil
}

func (s *Service) marks(ctx context.Context, m Move) (from, to *agentapi.MoveState, err error) {
	if from, err = s.status(ctx, m.From.ID, m, m.ID); err == nil {
		to, err = s.status(ctx, m.To.ID, m, m.ID)
	}
	return from, to, err
}

func (s *Service) markOn(ctx context.Context, id string, in *agentapi.MarkMoveRequest) error {
	return s.ask(ctx, id, in.GetMoveId(), host.MoveMarked, func(ctx context.Context, c agentapi.HostServiceClient) (answered, error) { return c.MarkMove(ctx, in) })
}

// unmark ends a move's mark on a host. One that has none of it is as asked.
// another says that the stack which starts there next is not the one that the
// move was of.
func (s *Service) unmark(ctx context.Context, id, stack, move string, another bool) error {
	err := s.ask(ctx, id, move, host.MoveCancelled, func(ctx context.Context, c agentapi.HostServiceClient) (answered, error) {
		return c.CancelMove(ctx, &agentapi.CancelMoveRequest{Stack: stack, MoveId: move, AnotherStack: another})
	})
	var refused *hostdeploy.Refused
	if errors.As(err, &refused) && refused.Refusal.GetReason() == "not_found" {
		return nil
	}
	return err
}

// stateOf checks that an answer has the state that the call is for.
func stateOf(answer *agentapi.MoveAnswer, id, want string) error {
	state := answer.GetState()
	if state == nil {
		return &hostdeploy.Refused{Refusal: answer.GetRefusal()}
	}
	if state.GetMoveId() != id || state.GetState() != want {
		return &Reason{Code: "answer_unexpected", Detail: "it answered that the move is " + state.GetState() + " there, not " + want}
	}
	return nil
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
