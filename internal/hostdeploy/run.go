package hostdeploy

import (
	"context"
	"sync"

	"google.golang.org/protobuf/proto"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/store"
)

// maxEvents and maxEventBytes bound what a Run keeps for pages that attach late:
// how many events, and their encoded size in all.
const (
	maxEvents     = 5000
	maxEventBytes = 8 << 20
)

// Run follows one Apply that Brine is driving. It outlives the browser request
// that started it, so a page can attach again and read from where it stopped.
type Run struct {
	ID    string
	Stack store.StackID
	// Action is the request's, for the words of its progress.
	Action Action

	mu      sync.Mutex
	events  []*agentapi.DeployEvent
	dropped int
	size    int // of events, encoded
	done    bool
	result  *agentapi.DeployResult
	refusal *agentapi.Refusal
	err     error
	wake    chan struct{}
}

func newRun(stack store.StackID, id string) *Run {
	return &Run{ID: id, Stack: stack, wake: make(chan struct{})}
}

func (r *Run) notify() {
	close(r.wake)
	r.wake = make(chan struct{})
}

func (r *Run) add(e *agentapi.DeployEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := proto.Size(e)
	// One that could never be kept takes no place in the count: the events
	// before it stay, and a reader's position still holds.
	if n > maxEventBytes {
		return
	}
	for len(r.events) > 0 && (len(r.events) >= maxEvents || r.size+n > maxEventBytes) {
		r.size -= proto.Size(r.events[0])
		r.events[0] = nil // the array behind the slice would still hold it
		r.events = r.events[1:]
		r.dropped++
	}
	r.events = append(r.events, e)
	r.size += n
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
		start := max(from-r.dropped, 0)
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
