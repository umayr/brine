package repos

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/umayr/brine/internal/store"
)

const (
	pollTick   = 30 * time.Second
	maxBackoff = time.Hour
	// syncsAtOnce is how many repositories are fetched at the same time, so that
	// a remote that hangs does not hold up the others.
	syncsAtOnce = 4
)

// Run fetches each repository on its interval until ctx ends, a few at a time,
// and calls moved for each stack whose folder changed.
//
// Cost: one fetch per repository per interval (5m unless set, never under 1m);
// per sync, two local Git processes for each stack added from it; a search only
// when the repository changed. A submodule is fetched only when its commit is
// new, and one that fails is asked for less and less. Nothing per container. A
// repository that fails is tried half as often each time, down to once an hour.
func (s *Service) Run(ctx context.Context, moved func(store.StackID)) {
	var mu sync.Mutex // of the maps
	due, failures, running := map[string]time.Time{}, map[string]int{}, map[string]bool{}
	slots := make(chan struct{}, syncsAtOnce)
	var syncs sync.WaitGroup
	defer syncs.Wait()
	one := func(r Repository) {
		syncCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		ids, err := s.sync(syncCtx, r.ID, false)
		for _, id := range ids {
			moved(id)
		}
		mu.Lock()
		defer mu.Unlock()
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
		delete(running, r.ID)
	}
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
			mu.Lock()
			start := !running[r.ID] && !time.Now().Before(due[r.ID])
			running[r.ID] = running[r.ID] || start
			mu.Unlock()
			if !start {
				continue
			}
			select {
			case <-ctx.Done():
				return
			case slots <- struct{}{}:
			}
			syncs.Go(func() { defer func() { <-slots }(); one(r) })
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
