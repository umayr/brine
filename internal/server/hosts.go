package server

import (
	"context"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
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
	s.hosts.Paired = dir
	s.mount.EnableHosts(dir)
	s.serveHostStacks()
}

// serveHostStacks gives the API the stacks that deploy through an agent.
func (s *Server) serveHostStacks() {
	s.mount.SetDiskUsage(s.deploys.Requests)
	s.mount.OnRemoveSecretFiles(s.deploys.RemoveSecretFiles)
	s.mount.SetHostStacks(hostStacks{s})
}

// SetPairingOff is startup-only: no host can be paired, for reason, one sentence
// that the Hosts page shows.
func (s *Server) SetPairingOff(reason string) { s.web.SetPairingOff(reason) }

// EnableLocalAgent makes local stacks plan, deploy, stop and take down through
// Brine's own agent, reached through client, as hostdeploy.LocalHost. It is
// startup-only, before the server runs, and works with or without paired hosts.
func (s *Server) EnableLocalAgent(client agentapi.HostServiceClient) {
	s.hosts.Local = client
	if abs, err := filepath.Abs(s.cfg.DataDir); err == nil {
		s.web.SetLocalStackData(filepath.Join(abs, "local-agent", "stacks"))
	}
	s.mount.EnableLocalDeploys()
	s.serveHostStacks()
}

// SetLocalDeploysOff is startup-only: stacks on this machine cannot deploy, for
// reason, a fixed sentence the pages and the API show. Their reads still work.
func (s *Server) SetLocalDeploysOff(reason string) {
	s.hosts.LocalOff = reason
	s.mount.SetLocalDeploysOff(reason)
}

// SetShutdownDrain is startup-only: drain runs first when Brine stops, and
// returns once the deploys Brine's own agent is running have finished or its
// wait ran out, with the deadline by which the stop must be over. Until then
// the webhook trigger worker and Git auto-deploy may record how what they
// started ended.
func (s *Server) SetShutdownDrain(drain func() time.Time) { s.drain = drain }

// openDeploys makes what deploys stacks. Its records are kept below the data
// directory, so Brine's backup has them.
func (s *Server) openDeploys() error {
	requests := hostdeploy.New(s.hosts, hostdeploy.NewStore(filepath.Join(s.cfg.DataDir, "host-deploys")), s.secrets)
	requests.BrineVersion = s.cfg.Version
	requests.Known = func(stack string) (time.Time, error) {
		st, err := s.store.Get(stack)
		if err != nil {
			return time.Time{}, err
		}
		return st.CreatedAt, nil
	}
	requests.StackState = func() (string, error) {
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
	requests.Login = s.registryLogins.For
	requests.BackupJob = func(ctx context.Context, stack string) (string, error) {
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
	requests.Journal = webhookDeployJournal{s}
	requests.OnWaiting = s.publishWaiting
	deps := deploys.Deps{Stacks: s.store, Requests: requests, Hosts: s.hosts, Git: s.git, Repos: s.repos, Engine: s.cfg.Engine, Timeout: s.cfg.DeployTimeout}
	deps.Waits = func(st *store.Stack) ([]string, time.Time) {
		if s.keeper == nil {
			return nil, time.Time{}
		}
		return s.keeper.waiting(s.keptTarget(st), webhookStackID(st))
	}
	if s.cfg.DataDir != "" {
		deps.Checks = filepath.Join(s.cfg.DataDir, "update-checks.json")
	}
	if s.cfg.WebhooksEnabled {
		deps.Webhooks = func() *webhooks.Service { return s.webhooks }
	}
	if s.agent != nil {
		deps.Dill = s.agent.Dill()
		if e := s.agent.Engine(); e != nil {
			deps.Here = e.ListContainers
		}
	}
	var err error
	if s.deploys, err = deploys.New(deps); err != nil {
		return err
	}
	s.web.EnableDeploys(s.deploys)
	return nil
}
