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
