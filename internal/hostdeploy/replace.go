package hostdeploy

import (
	"context"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
)

// KeptContainers lists what a take-over left stopped on the stack's host. An
// error is never an empty list.
func (s *Service) KeptContainers(ctx context.Context, stack, host string) ([]*agentapi.KeptContainer, error) {
	c, _, err := s.describe(ctx, host)
	if err != nil {
		return nil, err
	}
	resp, err := c.KeptContainers(ctx, &agentapi.KeptContainersRequest{Stack: stack})
	if err != nil {
		return nil, err
	}
	if resp.GetKept() == nil {
		return nil, &Refused{Refusal: resp.GetRefusal()}
	}
	return resp.GetKept().GetItems(), nil
}

// RemoveKept removes these kept containers, and nothing of their data. It
// returns the names of those removed, also beside an error.
func (s *Service) RemoveKept(ctx context.Context, stack, host string, ids []string) ([]string, error) {
	audit.NoteTarget(ctx, host, stack, "")
	c, _, err := s.describe(ctx, host)
	if err != nil {
		return nil, err
	}
	resp, err := c.RemoveKeptContainers(ctx, &agentapi.RemoveKeptContainersRequest{Stack: stack, Ids: ids})
	if err != nil {
		return nil, err
	}
	for _, name := range resp.GetRemoved() {
		audit.NoteEach(ctx, host, name, true)
	}
	if resp.GetRefusal() != nil {
		return resp.GetRemoved(), &Refused{Refusal: resp.GetRefusal()}
	}
	return resp.GetRemoved(), nil
}
