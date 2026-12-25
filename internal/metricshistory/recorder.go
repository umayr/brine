package metricshistory

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/umayr/brine/internal/agentapi"
)

// Interval is how often a recorded host is sampled.
const Interval = 60 * time.Second

// Directory names the hosts to record and reaches them.
type Directory interface {
	// Hosts lists the hosts to record now: connected, and offering metrics.
	Hosts() []string
	Client(id string) (agentapi.HostServiceClient, error)
}

// Run holds one metrics stream for each host the directory lists, recording
// every sample, until ctx ends or the store is closed. Once an hour it deletes
// what is older than the days to keep, which reads the whole file. It looks at the directory
// again every rescan: a new host gets a stream, and a host that is gone (revoked
// or disconnected) has its stream cancelled. Run returns only after every
// stream it opened has ended.
func (s *Store) Run(ctx context.Context, dir Directory, interval, rescan time.Duration) {
	var wg sync.WaitGroup
	defer wg.Wait() // after cancel, below: every stream ends first
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type stream struct{ stop context.CancelFunc }
	streams := map[string]*stream{}
	ended := make(chan *stream)
	tick := time.NewTicker(rescan)
	defer tick.Stop()
	scan := func() {
		want := map[string]bool{}
		for _, id := range dir.Hosts() {
			want[id] = true
		}
		for id, st := range streams {
			if !want[id] {
				st.stop()
				delete(streams, id)
			}
		}
		for id := range want {
			if streams[id] != nil {
				continue
			}
			client, err := dir.Client(id)
			if err != nil {
				continue
			}
			streamCtx, stop := context.WithCancel(ctx)
			st := &stream{stop}
			streams[id] = st
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer stop()
				s.follow(streamCtx, id, client, interval)
				select {
				case ended <- st:
				case <-ctx.Done():
				}
			}()
		}
	}
	scan()
	var trimmed time.Time
	for {
		if now := time.Now(); now.Sub(trimmed) >= time.Hour {
			trimmed = now
			if err := s.trim(ctx); err != nil {
				log.Printf("metrics history: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if s.isClosed() {
				return
			}
			scan()
		case st := <-ended:
			// The next look at the directory opens another stream if the
			// host is still there. A stream that was already replaced is
			// not the current one.
			for id, current := range streams {
				if current == st {
					delete(streams, id)
				}
			}
		}
	}
}

func (s *Store) follow(ctx context.Context, id string, client agentapi.HostServiceClient, interval time.Duration) {
	seconds := uint32(interval / time.Second)
	stream, err := client.StreamHostMetrics(ctx, &agentapi.StreamHostMetricsRequest{IntervalSeconds: seconds})
	if err != nil {
		return
	}
	for {
		msg, err := stream.Recv()
		if err != nil || s.isClosed() {
			return
		}
		// Brine's clock, not the host's, so that every host's samples line up.
		sample := Sample{At: time.Now(), CPU: msg.CpuUsedRatio, Load: msg.LoadPerCore, MemoryTotal: msg.MemoryTotalBytes, MemoryAvailable: msg.MemoryAvailableBytes}
		if d := msg.GetEngineDisk(); d != nil && d.GetTotalBytes() > 0 {
			total, available := d.GetTotalBytes(), d.GetAvailableBytes()
			sample.DiskTotal, sample.DiskAvailable = &total, &available
		}
		s.Record(id, sample)
	}
}
