package webhooks

import (
	"cmp"
	"context"
	"sync/atomic"
	"time"
)

// sampler takes Config.Sample again and again beside the delivery worker.
type sampler struct {
	sample func(context.Context) error
	state  atomic.Value // what health says, once it ran
}

func (s *sampler) health() string {
	if s.sample == nil {
		return "disabled"
	}
	state, _ := s.state.Load().(string)
	return cmp.Or(state, "stopped")
}

func (s *sampler) run(ctx context.Context) {
	if s.sample == nil {
		return
	}
	defer s.state.Store("stopped")
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		s.state.Store("running")
		bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
		e := s.sample(bounded)
		cancel()
		if e != nil {
			s.state.Store("unavailable")
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}
