package server

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/secretbindings"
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
	if abs, err := filepath.Abs(s.cfg.DataDir); err == nil {
		s.web.SetLocalStackData(filepath.Join(abs, "local-agent", "stacks"))
	}
	s.mount.SetHostStacks(hostStacks{s})
	s.mount.EnableLocalDeploys()
}

// SetLocalDeploysOff is startup-only: stacks on this machine cannot deploy, for
// reason, a fixed sentence the pages and the API show. Their reads still work.
func (s *Server) SetLocalDeploysOff(reason string) {
	s.web.SetLocalDeploysOff(reason)
	s.mount.SetLocalDeploysOff(reason)
}

// SetShutdownDrain is startup-only: drain runs first when Brine stops, and
// returns once the deploys Brine's own agent is running have finished or its
// wait ran out, with the deadline by which the stop must be over. Until then
// the webhook trigger worker and Git auto-deploy may record how what they
// started ended.
func (s *Server) SetShutdownDrain(drain func() time.Time) { s.drain = drain }

// NoteLocalInventory hands the pages what Brine found at startup about local
// stacks that its own agent refuses or handles differently.
func (s *Server) NoteLocalInventory(inv web.LocalInventory) { s.web.NoteLocalInventory(inv) }

// hostDeploys is the one deploy service, shared by paired hosts and Brine's own
// agent. Its records are kept below the data directory, so Brine's backup has
// them.
func (s *Server) hostDeploys() *hostdeploy.Service {
	if s.deploys == nil {
		s.deploys = hostdeploy.New(s.deployDirectory(), hostdeploy.NewStore(filepath.Join(s.cfg.DataDir, "host-deploys")), s.secrets)
		s.deploys.BrineVersion = s.Version
		s.deploys.LocalGate = s.localGate
		s.deploys.Quarantine = s.quarantined
		s.deploys.Known = func(stack string) (time.Time, error) {
			st, err := s.store.Get(stack)
			if err != nil {
				return time.Time{}, err
			}
			return st.CreatedAt, nil
		}
		s.deploys.Journal = webhookDeployJournal{s}
	}
	return s.deploys
}

// quarantined is the process quarantine the runner's coordinator checks: a
// record the dill program left before the upgrade refuses the stack on every
// path through Brine's own agent, as it did on the API's.
func (s *Server) quarantined(stack string) error {
	if s.agent == nil || s.agent.Dill() == nil || s.agent.Dill().Coordinator.CheckAdmission == nil {
		return hostdeploy.ErrNoQuarantine
	}
	return s.agent.Dill().Coordinator.CheckAdmission(secretbindings.DeploymentID(stack))
}

// errNoLegacyGate refuses a local deploy when the gate was never wired: a
// missing gate must not admit a legacy mutation.
var errNoLegacyGate = errors.New("the legacy secret gate is not configured")

// localGate is the gate the dill program applied to a stack on this machine
// before a deploy, start, restart or teardown: the runner's legacy secret and
// broker gate, read when it is called, since Run adds the broker's part.
// Without it nothing is admitted.
func (s *Server) localGate(ctx context.Context, stack string) error {
	if s.agent == nil || s.agent.Dill() == nil || s.agent.Dill().BeforeLegacyAction == nil {
		return errNoLegacyGate
	}
	st, err := s.store.Get(stack)
	if err != nil {
		return err
	}
	return s.agent.Dill().BeforeLegacyAction(ctx, st.PklPath)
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
