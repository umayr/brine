package host

import (
	"fmt"
	"runtime/debug"
	"sync"
	"time"

	"github.com/umayr/brine/dill/internal/log"
)

// emitter hands events to the caller's callback from one goroutine, in order.
// It never waits for the callback: an event that finds the queue full is
// dropped, which shows as a gap in Seq.
type emitter struct {
	id    string
	fn    func(Event)
	mu    sync.Mutex
	seq   uint64
	queue chan Event
	done  chan struct{}
}

const eventQueue = 256

func newEmitter(id string, fn func(Event)) *emitter {
	e := &emitter{id: id, fn: fn}
	if fn != nil {
		e.queue = make(chan Event, eventQueue)
		e.done = make(chan struct{})
		go e.deliver(e.queue)
	}
	return e
}

// deliver is given the queue, since close may clear e.queue before it runs.
func (e *emitter) deliver(queue <-chan Event) {
	defer close(e.done)
	for event := range queue {
		e.call(event)
	}
}

// call recovers a panic of the callback: it must not end the operation.
func (e *emitter) call(event Event) {
	defer func() {
		if value := recover(); value != nil {
			logger.Error("recovered a panic of the event callback", "id", e.id, "type", fmt.Sprintf("%T", value), "trace", string(debug.Stack()))
		}
	}()
	e.fn(event)
}

func (e *emitter) emit(kind EventKind, resource *Resource, verb Verb, reason Reason, text string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seq++
	if e.fn == nil {
		return
	}
	event := Event{Seq: e.seq, RequestID: e.id, Time: time.Now().UTC(), Kind: kind, Resource: resource, Verb: verb, Reason: reason, Detail: cut(text, MaxDetailBytes)}
	select {
	case e.queue <- event:
	default:
	}
}

// last is the Seq of the last event.
func (e *emitter) last() uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.seq
}

// close waits for the callback to return from the last event. Nothing is
// emitted after it.
func (e *emitter) close() {
	if e.fn == nil {
		return
	}
	e.mu.Lock()
	if e.queue != nil {
		close(e.queue)
		e.queue = nil
	}
	e.mu.Unlock()
	<-e.done
}
