package server

import (
	"context"
	"path/filepath"
	"time"

	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/web"
)

// enableGroups keeps the groups of stacks. It is startup-only.
func (s *Server) enableGroups() {
	if s.web == nil || s.store == nil || s.cfg.DataDir == "" {
		return
	}
	s.web.EnableGroups(groups.Open(filepath.Join(s.cfg.DataDir, "groups.json"), web.StackIdentity(s.store)))
}

// startGroupRules brings the update rules that stacks have from their groups up
// to date now and once a minute, until ctx ends. It reads the groups file, the
// triggers and each such stack, and asks no host: see web.SyncGroupRules. The
// returned function waits for it.
func (s *Server) startGroupRules(ctx context.Context) func() {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for tick := time.NewTicker(time.Minute); ; {
			s.web.SyncGroupRules(ctx)
			select {
			case <-ctx.Done():
				tick.Stop()
				return
			case <-tick.C:
			}
		}
	}()
	return func() { <-done }
}
