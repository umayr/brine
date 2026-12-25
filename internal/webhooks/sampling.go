package webhooks

import (
	"context"
	"time"
)

// startSampling samples beside the delivery worker, until the returned function
// has waited for the last sample.
func (s *Service) startSampling(ctx context.Context) func() {
	if s.cfg.Sample == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer s.samplingStatus.Store(3)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			if ctx.Err() != nil {
				return
			}
			s.samplingStatus.Store(1)
			bounded, c := context.WithTimeout(ctx, 30*time.Second)
			e := s.cfg.Sample(bounded)
			c()
			if e != nil {
				s.samplingStatus.Store(2)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() { cancel(); <-done }
}
