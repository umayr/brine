package engine

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// Pages that are open at the same time read an engine once between them. Only a
// reader that only shows what it reads asks for this, with SharedRead: a read
// that decides what may be changed is always its own.

// SharedFor is how long a shared read is served again.
const SharedFor = 2 * time.Second

// sharedTimeout bounds a shared read, which no one caller can cancel.
const sharedTimeout = 15 * time.Second

var changes atomic.Uint64

// Changed says that something on an engine changed, or is about to. No read
// that began before is given to anyone who asks after.
func Changed() { changes.Add(1) }

// Changes counts the calls of Changed, for a cache of its own to compare.
func Changes() uint64 { return changes.Load() }

// Changing brackets an action: defer engine.Changing()().
func Changing() func() {
	Changed()
	return Changed
}

type sharedKey struct{}

// SharedRead marks reads made with ctx as ones that may be shared.
func SharedRead(ctx context.Context) context.Context { return SharedReadSince(ctx, "") }

// SharedReadSince is SharedRead for a caller that counts changes elsewhere:
// only reads with the same count are shared.
func SharedReadSince(ctx context.Context, count string) context.Context {
	return context.WithValue(ctx, sharedKey{}, count)
}

// IsSharedRead reports whether ctx was marked by SharedRead.
func IsSharedRead(ctx context.Context) bool {
	_, shared := ctx.Value(sharedKey{}).(string)
	return shared
}

// Reads holds the shared reads of one source. The zero value is ready.
type Reads struct {
	mu sync.Mutex
	by map[string]*sharedRead
}

type sharedRead struct {
	done    chan struct{}
	changes uint64
	// Set before done is closed, under mu.
	val any
	err error
	at  time.Time
}

func (c *sharedRead) usable(now time.Time) bool {
	select {
	case <-c.done:
		return c.err == nil && now.Sub(c.at) < SharedFor
	default:
		return true
	}
}

// Share answers key with the read that is running, or with one that worked less
// than SharedFor ago, and otherwise starts one. A read that failed is not kept,
// and a caller who leaves does not cancel it for the others.
func Share[T any](r *Reads, ctx context.Context, key string, read func(context.Context) (T, error)) (T, error) {
	var zero T
	now, current := time.Now(), Changes()
	if count, _ := ctx.Value(sharedKey{}).(string); count != "" {
		key += "\x00" + count
	}
	r.mu.Lock()
	call := r.by[key]
	if call == nil || call.changes != current || !call.usable(now) {
		if r.by == nil {
			r.by = map[string]*sharedRead{}
		}
		for k, old := range r.by {
			if !old.usable(now) || old.changes != current {
				delete(r.by, k)
			}
		}
		call = &sharedRead{done: make(chan struct{}), changes: current}
		r.by[key] = call
		go func() {
			bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), sharedTimeout)
			defer cancel()
			val, err := read(bounded)
			r.mu.Lock()
			defer r.mu.Unlock()
			call.val, call.err, call.at = val, err, time.Now()
			close(call.done)
		}()
	}
	r.mu.Unlock()
	select {
	case <-call.done:
		val, _ := call.val.(T)
		return val, call.err
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}
