package server

import (
	"context"
	"time"
)

// syncGroupRules brings the update rules that stacks have from their groups up to
// date now and once a minute, until ctx ends. It reads the groups file, the
// triggers and each such stack, and asks no host: see web.SyncGroupRules.
func (s *Server) syncGroupRules(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for ctx.Err() == nil {
		s.web.SyncGroupRules(ctx)
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
}
