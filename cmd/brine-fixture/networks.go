package main

import (
	"context"
	"net/netip"
	"slices"
	"sync"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/engine"
)

// missingNetworkName is the external network a plan of this fixture misses until
// it is made.
const missingNetworkName = "shared"

// fixtureNetworks are those made and removed while the fixture runs.
type fixtureNetworks struct {
	mu   sync.Mutex
	made []engine.NetworkResource
}

func (n *fixtureNetworks) list() []engine.NetworkResource {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.made)
}

func (n *fixtureNetworks) has(name string) bool {
	return slices.ContainsFunc(n.list(), func(r engine.NetworkResource) bool { return r.Name == name })
}

func (e agentEngine) CreateNetwork(_ context.Context, spec engine.NetworkSpec) error {
	e.networks.mu.Lock()
	defer e.networks.mu.Unlock()
	made := engine.NetworkResource{ID: hexRun("c", 64), Name: spec.Name, Driver: "bridge", Scope: "local", Containers: []string{}, MadeByBrine: true}
	if spec.Subnet != "" {
		made.Subnets = []string{spec.Subnet}
	}
	e.networks.made = append(e.networks.made, made)
	return nil
}

func (e agentEngine) RemoveNetwork(_ context.Context, id string) error {
	e.networks.mu.Lock()
	defer e.networks.mu.Unlock()
	e.networks.made = slices.DeleteFunc(e.networks.made, func(r engine.NetworkResource) bool { return r.ID == id })
	return nil
}

func (agentEngine) HostRoutes(context.Context, string) ([]engine.Route, error) {
	return []engine.Route{{Prefix: netip.MustParsePrefix("198.51.100.0/24"), Interface: "eth0"}}, nil
}

// idleDeployer is Dill with nothing under way.
type idleDeployer struct{ agenthost.Deployer }

func (idleDeployer) HoldApplies() (func(), error) { return func() {}, nil }
func (idleDeployer) KeptContainers(context.Context, string) ([]host.KeptContainer, error) {
	return nil, nil
}
func (idleDeployer) RemoveKept(context.Context, string, []string) ([]string, error) { return nil, nil }
