package server

import (
	"context"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
)

// EnableHosts adds the paired hosts to the Hosts page, and ?host=<id> to the
// API's container and image routes. It is startup-only, before the server runs.
// Without it the page lists only Brine's own machine, a host's page answers 404
// and the API answers 404 for any named host.
func (s *Server) EnableHosts(dir hosts.Directory, pairing hosts.Pairing) {
	s.web.EnableHosts(dir, pairing)
	if ip := net.ParseIP(s.cfg.Bind); ip != nil && ip.IsLoopback() {
		s.web.SetLoopbackOnly()
	}
	s.deployDirectory().paired = dir
	s.web.EnableHostDeploys(s.hostDeploys())
	s.mount.EnableHosts(dir)
	s.mount.SetDiskUsage(s.hostDeploys())
	s.mount.OnRemoveSecretFiles(s.web.RemoveSecretFiles)
	s.mount.SetHostStacks(hostStacks{s})
}

// SetPairingOff is startup-only: no host can be paired, for reason, one sentence
// that the Hosts page shows.
func (s *Server) SetPairingOff(reason string) { s.web.SetPairingOff(reason) }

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
	s.mount.SetDiskUsage(s.hostDeploys())
	s.mount.EnableLocalDeploys()
	s.mount.OnRemoveSecretFiles(s.web.RemoveSecretFiles)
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

// hostDeploys is the one deploy service, shared by paired hosts and Brine's own
// agent. Its records are kept below the data directory, so Brine's backup has
// them.
func (s *Server) hostDeploys() *hostdeploy.Service {
	if s.deploys == nil {
		s.deploys = hostdeploy.New(s.deployDirectory(), hostdeploy.NewStore(filepath.Join(s.cfg.DataDir, "host-deploys")), s.secrets)
		s.deploys.BrineVersion = s.Version
		s.deploys.Known = func(stack string) (time.Time, error) {
			st, err := s.store.Get(stack)
			if err != nil {
				return time.Time{}, err
			}
			return st.CreatedAt, nil
		}
		s.deploys.StackState = func() (string, error) {
			stacks, err := s.store.List()
			if err != nil {
				return "", err
			}
			var out []string
			for _, st := range stacks {
				out = append(out, st.Name+" "+st.UpdatedAt.UTC().Format(time.RFC3339Nano))
			}
			slices.Sort(out)
			return strings.Join(out, "\n"), nil
		}
		s.deploys.Approval = func(stack string) (*store.Approval, error) {
			st, err := s.store.Get(stack)
			if err != nil {
				return nil, err
			}
			return st.Approval, nil
		}
		s.deploys.Login = s.registryLogins.For
		s.deploys.Changers = s.store.Changers
		s.deploys.ChangesDeployed = s.store.ChangesDeployed
		s.deploys.BackupJob = func(ctx context.Context, stack string) (string, error) {
			if s.webhooks == nil {
				return "", nil
			}
			st, err := s.store.Get(stack)
			if err != nil {
				return "", err
			}
			t, err := s.webhooks.BackupTrigger(ctx, webhookStackID(st))
			if err != nil || t == nil {
				return "", err
			}
			return t.Job, nil
		}
		s.deploys.Journal = webhookDeployJournal{s}
		s.deploys.OnWaiting = s.publishWaiting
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
