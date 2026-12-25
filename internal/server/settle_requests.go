package server

import (
	"context"
	"log"
	"sync"
	"time"
)

// settleRequestsInterval is also how soon after a host reconnects its open
// requests are asked about.
const settleRequestsInterval = 30 * time.Second

// settleRequests asks hosts what became of the requests that are open and that
// Brine is not driving, at once and then on every interval, until ctx ends. It
// only asks: nothing is sent again.
func (s *Server) settleRequests(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		if stacks, err := s.Stacks.List(); err != nil {
			log.Print("open deploy requests were not checked: the stacks cannot be read")
		} else {
			// Side by side, so that a host that does not answer delays no other.
			var wg sync.WaitGroup
			for _, st := range stacks {
				wg.Go(func() { s.deploys.Requests.SettleOpen(ctx, st.Name, st.CreatedAt) })
			}
			wg.Wait()
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
