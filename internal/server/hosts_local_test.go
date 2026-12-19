package server

import (
	"errors"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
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

// The deploy directory answers local with Brine's own agent and every other ID
// through the paired hosts, and says not connected for whichever is missing.
func TestDeployDirectoryRoutesLocalAndPairedHosts(t *testing.T) {
	d := &deployDirectory{}
	for _, id := range []string{hostdeploy.LocalHost, "h1"} {
		if _, err := d.Client(id); !errors.Is(err, hosts.ErrNotConnected) {
			t.Fatalf("%s with nothing enabled: %v", id, err)
		}
	}
	d.local = namedClient{name: "own"}
	if c, err := d.Client(hostdeploy.LocalHost); err != nil || c.(namedClient).name != "own" {
		t.Fatalf("local: %v %v", c, err)
	}
	if _, err := d.Client("h1"); !errors.Is(err, hosts.ErrNotConnected) {
		t.Fatalf("a paired host without hosts: %v", err)
	}
	d.paired = pairedOnly{}
	if c, err := d.Client("h1"); err != nil || c.(namedClient).name != "h1" {
		t.Fatalf("paired: %v %v", c, err)
	}
	if c, _ := d.Client(hostdeploy.LocalHost); c.(namedClient).name != "own" {
		t.Fatal("local went to the paired hosts")
	}
}

// Brine's own agent and paired hosts share one deploy service, in either order.
func TestLocalAgentAndHostsShareOneDeployService(t *testing.T) {
	s, _, _, _ := dispatcherServer(t)
	s.EnableLocalAgent(namedClient{name: "own"})
	first := s.hostDeploys()
	s.deployDirectory().paired = pairedOnly{}
	if s.hostDeploys() != first || first.Dir != s.deployDirectory() {
		t.Fatal("a second deploy service")
	}
}
