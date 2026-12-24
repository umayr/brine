package repos

import (
	"context"
	"log"
	"time"
)

const (
	pollTick   = 30 * time.Second
	maxBackoff = time.Hour
)

// Run fetches each repository on its interval until ctx ends, one at a time, and
// calls moved for each stack whose folder changed.
//
// Cost: one fetch per repository per interval (5m unless set, never under 1m);
// per sync, two local Git processes for each stack added from it; a search only
// when the repository changed. A submodule is fetched only when its commit is
// new, and one that fails is asked for less and less. Nothing per container. A
// repository that fails is tried half as often each time, down to once an hour.
func (s *Service) Run(ctx context.Context, moved func(stack string)) {
	due := map[string]time.Time{}
	failures := map[string]int{}
	ticker := time.NewTicker(pollTick)
	defer ticker.Stop()
	s.sweep()
	for {
		s.finishAll(ctx)
		list, err := s.List()
		if err != nil {
			list = nil
		}
		for _, r := range list {
			if ctx.Err() != nil || time.Now().Before(due[r.ID]) {
				continue
			}
			syncCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			names, err := s.sync(syncCtx, r.ID, false)
			cancel()
			for _, name := range names {
				moved(name)
			}
			switch {
			case err == nil:
				delete(failures, r.ID)
			case failures[r.ID] == 0:
				// Its own words are on its page, not in the log.
				log.Printf("repository %q could not be synchronised", r.ID)
				fallthrough
			default:
				failures[r.ID]++
			}
			due[r.ID] = time.Now().Add(wait(r.Interval(), failures[r.ID]))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// wait is the time to the next sync after failures in a row.
func wait(interval time.Duration, failures int) time.Duration {
	d := interval
	for range failures {
		d *= 2
		if d >= maxBackoff {
			return max(interval, maxBackoff)
		}
	}
	return d
}
