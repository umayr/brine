package core

import (
	"context"
	"sync"
	"time"

	"github.com/umayr/brine/dill/internal/config"
)

// DefaultRestoreTimeout bounds a restore whose snapshot block sets no timeout.
// A restore is not bounded by the deployment's: cut short, it leaves the data
// unknown.
const DefaultRestoreTimeout = 6 * time.Hour

// RestoreTimeout is the longest the restore command of a service may run.
func RestoreTimeout(spec *config.Snapshot) time.Duration {
	if spec.Timeout == nil {
		return DefaultRestoreTimeout
	}
	return time.Duration(*spec.Timeout) * time.Second
}

// restoreBound is the longest a whole restore takes: the safety copy, the
// command, and stopping what uses the data.
func restoreBound(spec *config.Snapshot) time.Duration {
	return 2*RestoreTimeout(spec) + 10*time.Minute
}

// deployClock is a context that ends with its caller's, or once a deployment
// has used its time. The time stands still while a restore runs, which has its
// own.
type deployClock struct {
	context.Context // the caller's
	done            chan struct{}

	mu     sync.Mutex
	err    error
	left   time.Duration
	since  time.Time
	paused int
	timer  *time.Timer
}

func newDeployClock(ctx context.Context, limit time.Duration) (*deployClock, func()) {
	c := &deployClock{Context: ctx, done: make(chan struct{}), left: limit, since: time.Now()}
	c.mu.Lock()
	c.timer = time.AfterFunc(limit, func() { c.end(context.DeadlineExceeded) })
	c.mu.Unlock()
	stop := context.AfterFunc(ctx, func() { c.end(ctx.Err()) })
	return c, func() {
		stop()
		c.end(context.Canceled)
	}
}

func (c *deployClock) end(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		c.err = err
		c.timer.Stop()
		close(c.done)
	}
}

// pause stops the clock until the returned function is called.
func (c *deployClock) pause() (resume func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.paused == 0 && c.timer.Stop() {
		c.left -= time.Since(c.since)
	}
	c.paused++
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.paused--
		if c.paused == 0 && c.err == nil {
			c.since = time.Now()
			c.timer.Reset(max(c.left, 0))
		}
	}
}

func (c *deployClock) Done() <-chan struct{} { return c.done }

func (c *deployClock) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}
