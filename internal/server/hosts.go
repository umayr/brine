package server

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/jobclock"
	"github.com/umayr/brine/internal/repos"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// openDeploys makes what deploys stacks, and the repositories they come from. Its records are kept below the data
// directory, so Brine's backup has them.
func (s *Server) openDeploys() error {
	s.repos = repos.New(s.Config.DataDir, s.Stacks, s.Git, s.versions, func(ctx context.Context, id store.StackID) (func(), error) {
		return s.deploys.Lock(ctx, id)
	})
	requests := hostdeploy.Deps{Store: hostdeploy.NewStore(filepath.Join(s.Config.DataDir, "host-deploys")), Secrets: s.secrets,
		Login: s.registryLogins.For, Journal: webhookDeployJournal{s}, OnWaiting: s.publishWaiting,
		Limits: &hostdeploy.LimitStore{Dir: s.Config.DataDir}}
	s.limits = requests.Limits
	// The pages, which name the hosts, and the moves are opened after this.
	requests.HostName = func(host string) string { return s.web.HostName(host) }
	requests.Moving = func(stack store.StackID) error { return s.moves.Held(stack) }
	requests.Moved = func(stack store.StackID, host string) string { return s.moves.Arrived(stack, host) }
	requests.BackupJob = func(ctx context.Context, stack store.StackID) (string, error) {
		if s.webhooks == nil {
			return "", nil
		}
		st, err := s.Stacks.Get(stack)
		if err != nil {
			return "", err
		}
		t, err := s.webhooks.BackupTrigger(ctx, webhookStackID(st))
		if err != nil || t == nil {
			return "", err
		}
		return t.Job, nil
	}
	deps := deploys.Deps{Stacks: s.Stacks, Requests: requests, Hosts: s.Hosts, Git: s.Git, Repos: s.repos, Versions: s.versions, Engine: s.Config.Engine, Timeout: s.Config.DeployTimeout,
		Dill: s.Agent.Dill(), Here: s.Agent.Engine().ListContainers, Checks: filepath.Join(s.Config.DataDir, "update-checks.json")}
	deps.WaitFile = filepath.Join(s.Config.DataDir, "job-waits.json")
	deps.ScheduleFile = filepath.Join(s.Config.DataDir, scheduleFile)
	zone, set := os.LookupEnv("TZ")
	deps.Zone = jobclock.OpenZone(filepath.Join(s.Config.DataDir, jobclock.ZoneFile), zone, set)
	deps.AuditStart, deps.AuditSave = s.recordScheduledStart, s.recordScheduledSave
	if s.Auth != nil {
		deps.Standing = s.Auth
	}
	// Opened after this, where it is.
	deps.Webhooks = func() *webhooks.Service { return s.webhooks }
	deps.Waits = func(st *store.Stack) ([]string, time.Time) {
		if s.keeper == nil {
			return nil, time.Time{}
		}
		return s.keeper.waiting(s.keptTarget(st), webhookStackID(st))
	}
	var err error
	if s.deploys, err = deploys.New(deps); err != nil {
		return err
	}
	s.repos.SetRequests(s.deploys)
	s.gitDeployer = deploys.NewAutoDeployer(s.deploys, s.alertAutoDeploy)
	return nil
}
