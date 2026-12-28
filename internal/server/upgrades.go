package server

import (
	"context"
	"net/http"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/hosts"
)

// agentUpgrader has the agents of an earlier release upgrade themselves.
// *hosts.Manager is one.
type agentUpgrader interface {
	RunUpgrades(context.Context, hosts.Upgrades)
}

func (s *Server) workUpgrades() {
	upgrader, ok := s.Pairing.(agentUpgrader)
	if !ok {
		return
	}
	s.workers.start("the upgrading of agents", func(ctx context.Context) {
		upgrader.RunUpgrades(ctx, hosts.Upgrades{Auto: s.upgradesAgents, Record: s.recordUpgrade})
	})
}

func (s *Server) upgradesAgents() bool {
	checks := s.deploys.Updates()
	return checks != nil && checks.UpgradesAgents()
}

// recordUpgrade puts every attempt to upgrade an agent in the audit log, as it
// begins and as it ends.
func (s *Server) recordUpgrade(id, name, _ string) func(problem string) {
	e := audit.Entry{Time: time.Now(), Actor: "brine", Action: "host.upgrade", Object: name, Host: id, Result: audit.ResultStarted, Op: audit.NewOp()}
	s.audit.Record(e)
	return func(problem string) {
		e.Time, e.Result, e.Status = time.Now(), audit.ResultAccepted, http.StatusOK
		if problem != "" {
			e.Result, e.Status = audit.ResultError, http.StatusBadGateway
		}
		s.audit.Record(e)
	}
}
