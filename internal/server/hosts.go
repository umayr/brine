package server

import (
	"path/filepath"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/web"
)

// EnableHosts turns on the Hosts pages over the paired hosts, and ?host=<id> on
// the API's container and image routes. It is startup-only, before the server
// runs. Without it the pages answer 404, the navigation has no Hosts entry and
// the API answers 404 for any named host.
func (s *Server) EnableHosts(dir hosts.Directory, pairing hosts.Pairing) {
	s.web.EnableHosts(dir, pairing)
	s.deployDirectory().paired = dir
	s.web.EnableHostDeploys(s.hostDeploys())
	s.mount.EnableHosts(dir)
	s.mount.SetHostStacks(hostStacks{s})
}

// EnableLocalAgent makes local stacks plan, deploy, stop and take down through
// Brine's own agent, reached through client, as hostdeploy.LocalHost. It is
// startup-only, before the server runs, and works with or without paired hosts.
func (s *Server) EnableLocalAgent(client agentapi.HostServiceClient) {
	s.deployDirectory().local = client
	s.web.EnableHostDeploys(s.hostDeploys())
	s.web.EnableLocalDeploys()
	s.mount.SetHostStacks(hostStacks{s})
	s.mount.EnableLocalDeploys()
}

// NoteLocalInventory hands the pages what Brine found at startup about local
// stacks that its own agent refuses or handles differently.
func (s *Server) NoteLocalInventory(inv web.LocalInventory) { s.web.NoteLocalInventory(inv) }

// hostDeploys is the one deploy service, shared by paired hosts and Brine's own
// agent. Its records are kept below the data directory, so Brine's backup has
// them.
func (s *Server) hostDeploys() *hostdeploy.Service {
	if s.deploys == nil {
		s.deploys = hostdeploy.New(s.deployDirectory(), hostdeploy.NewStore(filepath.Join(s.cfg.DataDir, "host-deploys")), s.secrets)
	}
	return s.deploys
}

func (s *Server) deployDirectory() *deployDirectory {
	if s.deployDir == nil {
		s.deployDir = &deployDirectory{}
	}
	return s.deployDir
}

// deployDirectory reaches the hosts that deploy stacks: Brine's own agent as
// hostdeploy.LocalHost, and paired hosts by their IDs.
type deployDirectory struct {
	local  agentapi.HostServiceClient
	paired hosts.Directory
}

func (d *deployDirectory) Client(id string) (agentapi.HostServiceClient, error) {
	if id == hostdeploy.LocalHost {
		if d.local == nil {
			return nil, hosts.ErrNotConnected
		}
		return d.local, nil
	}
	if d.paired == nil {
		return nil, hosts.ErrNotConnected
	}
	return d.paired.Client(id)
}
