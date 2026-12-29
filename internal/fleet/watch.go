package fleet

import (
	"context"
	"sync"
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosts"
)

const (
	// watchReads is how many hosts are read at once.
	watchReads = 8
	// watchGrace is how long after it starts the watcher reports no host as
	// unreadable: agents take up to a minute to connect again after a restart.
	watchGrace = 2 * time.Minute
)

// HostRead is one background read of a host's containers. It is always a read
// made now, never a kept one.
type HostRead struct {
	Host       hosts.Host
	Containers []engine.ContainerInfo
	// Err is set when the host is not connected or its containers could not be
	// read. Containers then says nothing: it is not an empty host.
	Err error
	// Engine is the host's engine, for what the list does not carry.
	Engine engine.Engine

	dir hosts.Directory
}

// Current says whether the host is still listed, and connected, now.
func (r HostRead) Current() (listed, connected bool) {
	host, ok := r.dir.Get(r.Host.ID)
	return ok, ok && host.Connected && host.Refused == ""
}

// Watcher reads the containers of every paired host in the background, through
// the same one-read-at-a-time as everyone else, and keeps what it read for them.
// It never reads Here, so that what it tells observe is not sampled twice.
type Watcher struct {
	fleet   *Fleet
	observe func(context.Context, HostRead) // may be nil
	started time.Time                       // set by Run
	slots   chan struct{}

	mu   sync.Mutex
	busy map[string]bool // by host
	wg   sync.WaitGroup
}

// Watcher is a background reader of the hosts. observe is told of each read, one
// at a time for a host; it may be nil.
func (f *Fleet) Watcher(observe func(context.Context, HostRead)) *Watcher {
	return &Watcher{fleet: f, observe: observe, slots: make(chan struct{}, watchReads), busy: map[string]bool{}}
}

// Run reads every host now and then every interval, until ctx ends. It returns
// once no read of its own is left.
func (w *Watcher) Run(ctx context.Context, every time.Duration) {
	w.started = w.fleet.Now()
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	defer w.Wait()
	for ctx.Err() == nil {
		w.Pass(ctx)
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

// Pass starts a read of each host that has none running, and returns without
// waiting for any of them.
func (w *Watcher) Pass(ctx context.Context) {
	for _, host := range w.fleet.dir.List() {
		w.mu.Lock()
		running := w.busy[host.ID]
		w.busy[host.ID] = true
		w.mu.Unlock()
		if running {
			continue
		}
		w.wg.Go(func() {
			defer func() {
				w.mu.Lock()
				delete(w.busy, host.ID)
				w.mu.Unlock()
			}()
			w.read(ctx, host)
		})
	}
}

// Wait returns once the reads that were started have ended.
func (w *Watcher) Wait() { w.wg.Wait() }

func (w *Watcher) read(ctx context.Context, host hosts.Host) {
	out := HostRead{Host: host, dir: w.fleet.dir, Engine: w.fleet.Engine(host.ID)}
	if host.Refused != "" || !host.Connected {
		// Nothing is asked, so it takes no slot from a host that can answer.
		out.Err = hosts.ErrNotConnected
	} else {
		select {
		case w.slots <- struct{}{}:
			defer func() { <-w.slots }()
		case <-ctx.Done():
			return
		}
		val, err := w.fleet.Read(ctx, host.ID, KindContainers)
		if out.Err = err; err == nil {
			out.Containers = val.([]engine.ContainerInfo)
		}
	}
	// A stopping Brine closes every connection, which says nothing of the hosts.
	if w.observe == nil || ctx.Err() != nil {
		return
	}
	if listed, _ := out.Current(); !listed {
		return
	}
	if out.Err != nil && !w.started.IsZero() && w.fleet.Now().Sub(w.started) < watchGrace {
		return
	}
	w.observe(ctx, out)
}
