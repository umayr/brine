package webhooks

import (
	"context"
	"log"
	"sync"
	"sync/atomic"
	"time"
)

// worker is a loop in the background, of which one runs at a time.
type worker struct {
	mu      sync.Mutex
	closed  bool
	running bool
	cancel  context.CancelFunc
	done    chan struct{} // of the last run
	beside  sync.WaitGroup
	failing atomic.Int32
	pause   time.Duration // the first after a storage failure
}

// begin starts a run. end waits for what runs beside it, which stops with ctx.
func (w *worker) begin(ctx context.Context) (run context.Context, end func(), e error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.running {
		return nil, nil, ErrConflict
	}
	run, w.cancel = context.WithCancel(ctx)
	w.running, w.done = true, make(chan struct{})
	return run, func() {
		w.cancel()
		w.beside.Wait()
		w.mu.Lock()
		defer w.mu.Unlock()
		close(w.done)
		w.running = false
	}, nil
}

// stop ends the run there is and allows no other. It answers how to wait.
func (w *worker) stop() (wait func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	if w.done == nil {
		return func() {}
	}
	w.cancel()
	done := w.done
	return func() { <-done }
}

// stopped reports whether a worker that ran does no more. One that never ran
// may still come.
func (w *worker) stopped() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closed || w.done != nil && !w.running
}

const maxStorageRetryPause = time.Minute

// untilStored runs a worker's step until it succeeds, pausing longer after each
// failure, so a storage error never ends a worker for good. While the step
// fails, failing counts it, which Health reports. It gives up only when ctx
// ends, and then returns the step's error.
func (w *worker) untilStored(ctx context.Context, step func() error) error {
	pause := w.pause
	failed := false
	defer func() {
		if failed {
			w.failing.Add(-1)
		}
	}()
	for {
		e := step()
		if e == nil || ctx.Err() != nil {
			return e
		}
		if !failed {
			failed = true
			w.failing.Add(1)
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

// Health describes worker liveness only. It never attests to target state,
// delivery success or execution success. A stopped worker does not empty queues.
// A failing worker cannot read or write its records and is trying again.
type Health struct {
	Delivery     WorkerState `json:"delivery"`
	Incoming     WorkerState `json:"incoming"`
	Observations WorkerState `json:"observations"`
}

func (s *Service) Health() Health {
	return Health{Delivery: s.delivery.health(), Incoming: s.incoming.health(), Observations: s.sampler.health()}
}

func (w *worker) health() WorkerState {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case !w.running:
		return WorkerStopped
	case w.failing.Load() > 0:
		return WorkerFailing
	}
	return WorkerRunning
}
