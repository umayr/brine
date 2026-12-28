package deploys

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

const (
	// savedTimeout bounds the plan of one saved change.
	savedTimeout = time.Minute
	// savedAgain is how long after a plan that failed the next one is made.
	savedAgain = 5 * time.Minute
)

// savedChecks has the saved source of each stack that was planned last.
type savedChecks struct {
	mu sync.Mutex
	by map[store.StackID]savedCheck
}

type savedCheck struct {
	source hostdeploy.SameSource
	again  time.Time // zero once a plan was made
}

// CheckSaved plans the stacks whose saved source is not what runs, once for each
// change, until ctx ends. A plan that finds nothing to change makes the source
// count as deployed (see Undeployed). It asks for one plan at a time, so that a
// person's plan finds the host free.
func (s *Service) CheckSaved(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		stacks, err := s.stacks.List()
		if err != nil {
			log.Print("saved changes were not checked: the stacks cannot be read")
		}
		for _, st := range stacks {
			if ctx.Err() != nil {
				return
			}
			s.checkSource(ctx, st)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// checkSource is CheckSaved of one stack. Source that an agent wrote waits for a
// person's plan, as nothing else may evaluate it. Without an answer from the
// host the source stays not deployed.
func (s *Service) checkSource(ctx context.Context, st *store.Stack) {
	if !s.Undeployed(st) || s.Requests.AgentSourceHeld(st.ID) != nil {
		return
	}
	host, _ := s.Host(st)
	read, err := s.Facts(st, host)
	if err != nil || read.Last == nil {
		return
	}
	source := hostdeploy.SameSource{Deploy: read.Last.RequestID, Files: s.sourceDigests(st).Files}
	if !s.saved.due(st.ID, source) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, savedTimeout)
	defer cancel()
	check := savedCheck{source: source}
	if _, err := s.Plan(ctx, st.Name, "", hostdeploy.ActionUp); err != nil {
		check.again = time.Now().Add(savedAgain)
	}
	s.saved.keep(st.ID, check)
}

// due reports whether source is still to be planned.
func (c *savedChecks) due(stack store.StackID, source hostdeploy.SameSource) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	last, ok := c.by[stack]
	return !ok || last.source != source || !last.again.IsZero() && time.Now().After(last.again)
}

func (c *savedChecks) keep(stack store.StackID, check savedCheck) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.by == nil {
		c.by = map[store.StackID]savedCheck{}
	}
	c.by[stack] = check
}
