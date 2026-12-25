package server

import (
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hosts"
)

type namedClient struct {
	agentapi.HostServiceClient
	name string
}

type pairedOnly struct{ hosts.Directory }

func (pairedOnly) Client(id string) (agentapi.HostServiceClient, error) {
	return namedClient{name: id}, nil
}

// Brine's own agent and paired hosts share one deploy service, in either order.
func TestLocalAgentAndHostsShareOneDeployService(t *testing.T) {
	s, _, _, _ := dispatcherServer(t)
	s.EnableLocalAgent(namedClient{name: "own"})
	first := s.deploys
	s.EnableHosts(pairedOnly{}, nil)
	if s.deploys != first || first.Requests.Dir != s.hosts || !first.LocalOn() || !first.PairedOn() {
		t.Fatal("a second deploy service")
	}
}
