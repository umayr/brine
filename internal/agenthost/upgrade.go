package agenthost

import (
	"context"

	"github.com/umayr/brine/internal/agentapi"
)

// Upgrades replaces the agent's own container with a later release.
// *selfupgrade.Agent is one.
type Upgrades interface {
	Describe(context.Context) *agentapi.SelfUpgrade
	Upgrade(ctx context.Context, version string) (agentapi.UpgradeCode, error)
}

func (s *Service) Upgrade(ctx context.Context, in *agentapi.UpgradeRequest) (*agentapi.UpgradeResponse, error) {
	if s.Upgrades == nil {
		return &agentapi.UpgradeResponse{Code: agentapi.UpgradeCode_UPGRADE_CODE_OFF}, nil
	}
	code, err := s.Upgrades.Upgrade(ctx, in.GetVersion())
	if err != nil {
		if s.Logf != nil {
			s.Logf("upgrade: %v", err)
		}
		return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "the agent did not take this upgrade")
	}
	return &agentapi.UpgradeResponse{Code: code}, nil
}

// HoldWork keeps new deploys, copies and uploads from starting until released,
// for the agent to be replaced. It is false while one runs.
func (s *Service) HoldWork() (release func(), ok bool) {
	s.deploying.mu.Lock()
	defer s.deploying.mu.Unlock()
	d := &s.deploying
	d.uploads.mu.Lock()
	uploading := d.uploads.n > 0
	d.uploads.mu.Unlock()
	if d.draining || len(d.running) > 0 || len(d.moves) > 0 || uploading {
		return nil, false
	}
	d.draining = true
	return func() {
		d.mu.Lock()
		d.draining = false
		d.mu.Unlock()
	}, true
}
