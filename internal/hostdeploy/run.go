package hostdeploy

import (
	"context"
	"sync"

	"github.com/umayr/brine/internal/agentapi"
)

// maxEvents bounds what a Run keeps for pages that attach late.
const maxEvents = 5000

// Run follows one Apply that Brine is driving. It outlives the browser request
// that started it, so a page can attach again and read from where it stopped.
type Run struct {
	ID    string
	Stack string

	mu      sync.Mutex
	events  []*agentapi.DeployEvent
	dropped int
	done    bool
	result  *agentapi.DeployResult
	refusal *agentapi.Refusal
	err     error
	wake    chan struct{}
}

func newRun(stack, id string) *Run { return &Run{ID: id, Stack: stack, wake: make(chan struct{})} }

func (r *Run) notify() {
	close(r.wake)
	r.wake = make(chan struct{})
}

func (r *Run) add(e *agentapi.DeployEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.events) >= maxEvents {
		r.events = r.events[1:]
		r.dropped++
	}
	r.events = append(r.events, e)
	r.notify()
}

func (r *Run) setResult(x *agentapi.DeployResult) { r.mu.Lock(); r.result = x; r.mu.Unlock() }
func (r *Run) setRefusal(x *agentapi.Refusal)     { r.mu.Lock(); r.refusal = x; r.mu.Unlock() }
func (r *Run) setError(err error) {
	r.mu.Lock()
	if r.err == nil {
		r.err = err
	}
	r.mu.Unlock()
}

func (r *Run) finish() {
	r.mu.Lock()
	r.done = true
	r.notify()
	r.mu.Unlock()
}

// Progress is what a reader has not seen yet.
type Progress struct {
	Events  []*agentapi.DeployEvent
	Next    int
	Done    bool
	Result  *agentapi.DeployResult
	Refusal *agentapi.Refusal
	// Err is set when the stream broke or could not be saved. The outcome is
	// then not known from this run: read Status.
	Err error
}

// Wait returns the events after index from, blocking until there are some, the
// run ends or ctx ends. Index counts events from the start of the run.
func (r *Run) Wait(ctx context.Context, from int) Progress {
	for {
		r.mu.Lock()
		start := from - r.dropped
		if start < 0 {
			start = 0
		}
		if start < len(r.events) || r.done {
			p := Progress{Next: r.dropped + len(r.events), Done: r.done, Result: r.result, Refusal: r.refusal, Err: r.err}
			if start < len(r.events) {
				p.Events = append([]*agentapi.DeployEvent(nil), r.events[start:]...)
			}
			r.mu.Unlock()
			return p
		}
		wake := r.wake
		r.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return Progress{Next: from}
		}
	}
}
