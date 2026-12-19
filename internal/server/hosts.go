package server

import (
	"context"
	"path/filepath"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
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
	svc := s.hostDeploys()
	svc.LocalDeployed = s.runnerDeployed
	s.web.EnableHostDeploys(svc)
	s.web.EnableLocalDeploys()
	s.mount.SetHostStacks(hostStacks{s})
	s.mount.EnableLocalDeploys()
}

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

// runnerDeployed says whether the dill program deployed the stack on this
// machine before Brine's own agent did: a deploy in the local attempt history
// that may have changed something, or a webhook or schedule deploy that ran
// here. A record that cannot be read counts as none, which only means the first
// deploy through the agent is reviewed as a take-over.
func (s *Server) runnerDeployed(name string) (bool, error) {
	st, err := s.store.Get(name)
	if err != nil {
		return false, nil
	}
	if attempts := s.web.LocalAttempts(); attempts != nil {
		if records, err := attempts.List(name, st.CreatedAt); err == nil {
			for _, r := range records {
				if r.Input.Action == "deploy" && (r.Operation == nil || r.Operation.Effects != "none") {
					return true, nil
				}
			}
		}
	}
	if s.webhooks != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		stackID, target := webhookStackID(st), (&webhookDispatcher{s: s}).localTargetID()
		if requests, err := s.webhooks.Requests(ctx, ""); err == nil && stackID != "" && target != "" {
			for _, r := range requests {
				b := r.Binding
				if b.StackID == stackID && b.TargetID == target && b.Action == "deploy" && (r.Outcome == "success" || r.Outcome == "unknown") {
					return true, nil
				}
			}
		}
	}
	return false, nil
}
