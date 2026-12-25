package secretbindings

import (
	"context"
	"testing"
	"time"
)

func TestCoordinatorSerializesDeployment(t *testing.T) {
	var c Coordinator
	unlock := c.Lock("a")
	done := make(chan struct{})
	go func() { defer close(done); u := c.Lock("a"); u() }()
	select {
	case <-done:
		t.Fatal("same deployment not locked")
	case <-time.After(20 * time.Millisecond):
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.LockContext(ctx, "a"); err == nil {
		t.Fatal("a cancelled wait took the lock")
	}
	other := c.Lock("b")
	other()
	unlock()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("lock not released")
	}
}

// A read waits for what may change the source and for nothing else, and each
// operation still waits for the one before it.
func TestCoordinatorReadsBesideARun(t *testing.T) {
	var c Coordinator
	now := func(lock func(context.Context, string) (func(), error)) func() {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()
		unlock, err := lock(ctx, "a")
		if err != nil {
			return nil
		}
		return unlock
	}
	run := now(c.RunContext)
	first, second := now(c.ReadContext), now(c.ReadContext)
	if run == nil || first == nil || second == nil {
		t.Fatal("a read waits for an operation that leaves the source alone")
	}
	if now(c.RunContext) != nil || now(c.LockContext) != nil {
		t.Fatal("two operations at once")
	}
	run()
	if now(c.LockContext) != nil {
		t.Fatal("the source can change while it is read")
	}
	first()
	second()
	change := now(c.LockContext)
	if change == nil || now(c.ReadContext) != nil {
		t.Fatal("a read beside a change")
	}
	change()
}
