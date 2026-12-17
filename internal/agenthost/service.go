// Package agenthost is what a Brine agent does on its host.
package agenthost

import (
	"context"

	"github.com/umayr/brine/internal/agentapi"
)

// Service answers Brine's calls. Calls it does not implement fail as
// unsupported.
type Service struct {
	agentapi.UnimplementedHostServiceServer
	// Version is the agent's own version.
	Version string
	// Access returns what the host allows now.
	Access func() agentapi.Access
}

func (s *Service) Describe(context.Context, *agentapi.DescribeRequest) (*agentapi.DescribeResponse, error) {
	return &agentapi.DescribeResponse{AgentVersion: s.Version, Access: s.Access()}, nil
}
