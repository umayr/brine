package webhooks

import (
	"context"
	"log"
	"sync/atomic"
	"time"
)

const maxStorageRetryPause = time.Minute

// untilStored runs a worker's step until it succeeds, pausing longer after each
// failure, so a storage error never ends a worker for good. While the step
// fails, failing counts it, which Health reports. It gives up only when ctx
// ends, and then returns the step's error.
func (s *Service) untilStored(ctx context.Context, failing *atomic.Int32, step func() error) error {
	pause := s.retryPause
	failed := false
	defer func() {
		if failed {
			failing.Add(-1)
		}
	}()
	for {
		e := step()
		if e == nil || ctx.Err() != nil {
			return e
		}
		if !failed {
			failed = true
			failing.Add(1)
			log.Printf("webhooks: storage failed, trying again: %v", e)
		}
		select {
		case <-ctx.Done():
			return e
		case <-time.After(pause):
		}
		pause = min(2*pause, maxStorageRetryPause)
	}
}
