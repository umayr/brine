package server

import (
	"context"
	"log"
	"slices"
	"time"
)

// workers is what Brine does by itself, until it stops.
type workers struct {
	ctx     context.Context // ends when Brine stops
	end     context.CancelFunc
	started []worker
}

type worker struct {
	name string // for the log, when it holds a stopping Brine up
	done chan struct{}
}

func newWorkers() workers {
	ctx, end := context.WithCancel(context.Background())
	return workers{ctx: ctx, end: end}
}

func (w *workers) start(name string, run func(context.Context)) {
	one := worker{name, make(chan struct{})}
	w.started = append(w.started, one)
	go func() { defer close(one.done); run(w.ctx) }()
}

// stop ends the workers and waits for them, the last one started first.
func (w *workers) stop() {
	w.end()
	for _, one := range slices.Backward(w.started) {
		<-one.done
	}
}

// await waits for workers that were ended, for up to grace in all, and logs each
// one still running then.
func (w *workers) await(grace time.Duration) {
	limit := time.After(max(grace, 0))
	for i, one := range w.started {
		select {
		case <-one.done:
		case <-limit:
			for _, late := range w.started[i:] {
				select {
				case <-late.done:
				default:
					log.Printf("Brine is stopping: %s was still running after %s; what it was waiting for may be recorded as unknown", late.name, grace)
				}
			}
			return
		}
	}
}
