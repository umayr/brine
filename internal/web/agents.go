package web

import (
	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/hostdeploy"
)

// EnableAgents is startup-only: it gives what agents may do the stacks' hosts
// and variables, and the pages about drafts what they show.
func (h *Handler) EnableAgents(server *agents.Server) {
	server.Deploy = func() *hostdeploy.Service { return h.hostDeploy }
	server.Host = h.deployHost
	server.Variables = h.hostVariables
	h.agents = server
}
