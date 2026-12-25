package dag

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// ImagePullTimeout is the least time one image pull of a deployment has. A pull
// takes what the line allows, so it is not part of the deployment's time limit,
// but a registry that hangs must not hold the stack's lock for ever.
const ImagePullTimeout = time.Hour

type clockKey struct{}

type pullFloorKey struct{}

// WithPullFloor replaces ImagePullTimeout for the pulls made under ctx, so that
// a test need not wait an hour.
func WithPullFloor(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, pullFloorKey{}, d)
}

// PullLimit is how long one image pull may take where the deployment's time
// limit is limit: the longer of that and ImagePullTimeout.
func PullLimit(ctx context.Context, limit time.Duration) time.Duration {
	floor, ok := ctx.Value(pullFloorKey{}).(time.Duration)
	if !ok {
		floor = ImagePullTimeout
	}
	return max(floor, limit)
}

// Pull pulls an image under PullLimit. The time does not count against the
// Clock that ctx is under, which stands still meanwhile.
func Pull(ctx context.Context, engine orchestrator.Engine, image, platform string, w io.Writer) error {
	var limit time.Duration
	caller := ctx
	if c, ok := ctx.Value(clockKey{}).(*Clock); ok {
		limit, caller = c.limit, c.Context
		defer c.Pause()()
	}
	limit = PullLimit(ctx, limit)
	bounded, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	err := engine.PullImage(bounded, image, orchestrator.PullOptions{Platform: platform}, w)
	if err != nil && ctx.Err() == nil && bounded.Err() != nil {
		return fmt.Errorf("the pull did not finish within %s: %w", limit, err)
	}
	if err == nil {
		// A clock learns of its caller's cancel a moment late, and one made
		// during the pull must not be lost.
		err = caller.Err()
	}
	return err
}

// Clock is a context that ends with its caller's, or once a deployment has used
// its time. The time stands still while something with a limit of its own runs:
// an image pull or a restore.
type Clock struct {
	context.Context // the caller's
	done            chan struct{}
	limit           time.Duration

	mu     sync.Mutex
	err    error
	left   time.Duration
	since  time.Time
	paused int
	timer  *time.Timer
}

// NewClock starts a Clock of limit. The returned function ends it.
func NewClock(ctx context.Context, limit time.Duration) (*Clock, func()) {
	c := &Clock{Context: ctx, done: make(chan struct{}), limit: limit, left: limit, since: time.Now()}
	c.mu.Lock()
	c.timer = time.AfterFunc(limit, func() { c.end(context.DeadlineExceeded) })
	c.mu.Unlock()
	stop := context.AfterFunc(ctx, func() { c.end(ctx.Err()) })
	return c, func() {
		stop()
		c.end(context.Canceled)
	}
}

func (c *Clock) end(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		c.err = err
		c.timer.Stop()
		close(c.done)
	}
}

// Pause stops the clock until the returned function is called.
func (c *Clock) Pause() (resume func()) {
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

// Value finds the innermost Clock a context is under.
func (c *Clock) Value(key any) any {
	if key == (clockKey{}) {
		return c
	}
	return c.Context.Value(key)
}

// Done is closed when the clock or the caller's context ends.
func (c *Clock) Done() <-chan struct{} { return c.done }

// Err says why Done is closed.
func (c *Clock) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}
