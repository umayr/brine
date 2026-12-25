package secretbindings

import (
	"context"
	"sync"

	"golang.org/x/sync/semaphore"
)

// Coordinator serializes Brine-managed operations for a deployment within one
// process. Callers must share the same instance and hold its lock across the
// entire workspace, preview, or lifecycle operation. It is not a host lock.
type Coordinator struct {
	mu    sync.Mutex
	locks map[string]*semaphore.Weighted
}

// all is what an operation takes, of which a read takes one.
const all = 1 << 30

func (c *Coordinator) of(deployment string) *semaphore.Weighted {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.locks == nil {
		c.locks = make(map[string]*semaphore.Weighted)
	}
	if c.locks[deployment] == nil {
		c.locks[deployment] = semaphore.NewWeighted(all)
	}
	return c.locks[deployment]
}

func (c *Coordinator) Lock(deployment string) func() {
	// Without a deadline or cancellation the wait cannot fail.
	unlock, _ := c.LockContext(context.Background(), deployment)
	return unlock
}

// LockContext waits for the same lock as Lock, but stops waiting on cancellation.
func (c *Coordinator) LockContext(ctx context.Context, deployment string) (func(), error) {
	return c.acquire(ctx, deployment, all, all)
}

// RunContext is LockContext for an operation that leaves the source of the
// deployment as it is: once it has the lock, reads go on beside it.
func (c *Coordinator) RunContext(ctx context.Context, deployment string) (func(), error) {
	return c.acquire(ctx, deployment, all, 1)
}

// ReadContext waits until nothing can be changing the source, and keeps it so.
// Reads go on beside each other.
func (c *Coordinator) ReadContext(ctx context.Context, deployment string) (func(), error) {
	return c.acquire(ctx, deployment, 1, 1)
}

func (c *Coordinator) acquire(ctx context.Context, deployment string, take, hold int64) (func(), error) {
	lock := c.of(deployment)
	if err := lock.Acquire(ctx, take); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		lock.Release(take)
		return nil, err
	}
	lock.Release(take - hold)
	return func() { lock.Release(hold) }, nil
}
