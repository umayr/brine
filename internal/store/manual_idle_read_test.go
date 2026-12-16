package store

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func idleIntent(n int) ManualDeploymentIntent {
	h := func(c string, k int) string { return strings.Repeat(c, k) }
	id := string("0123456789abcdef"[n%16])
	return ManualDeploymentIntent{Host: "h", Target: h("a", 64), Stack: "s" + string(rune('a'+n%20)), Mode: "start", Request: h(id, 16) + h(string("0123456789abcdef"[(n/16)%16]), 16), PriorRequest: h("b", 32), Journal: h("c", 32), Selection: "sha256:" + h("d", 64)}
}

// A concurrent read must never make a writer fail: writers use non-blocking locks.
func TestReadManualIntentsIfIdleNeverRefusesWriters(t *testing.T) {
	s, err := NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	reads := 0
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := s.ReadManualIntentsIfIdle(); err != nil && !errors.Is(err, ErrManualBusy) {
				t.Errorf("read: %v", err)
				return
			}
			// The History tab's read waits for writers instead of colliding with them.
			if _, err := s.ExistingManualIntents(); err != nil {
				t.Errorf("history-style read: %v", err)
				return
			}
			reads++
		}
	}()
	for i := 0; i < 60; i++ {
		in := idleIntent(i)
		if err := s.SaveManualIntent(in); err != nil {
			t.Fatalf("save %d refused during reads: %v", i, err)
		}
		if err := s.ResolveManualIntent(in); err != nil {
			t.Fatalf("resolve %d refused during reads: %v", i, err)
		}
		// The source policy save takes the same root lock; it is Linux-only.
		if err := s.SetSourceCheckpointDefault(context.Background(), i%2 == 0); err != nil && runtime.GOOS == "linux" {
			t.Fatalf("source save %d refused during reads: %v", i, err)
		}
	}
	close(stop)
	wg.Wait()
	if rows, err := s.ReadManualIntentsIfIdle(); err != nil || len(rows) != 60 {
		t.Fatalf("final read: %d rows, %v", len(rows), err)
	}
}

func TestReadManualIntentsIfIdleReportsBusy(t *testing.T) {
	s, err := NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	_, err = s.ReadManualIntentsIfIdle()
	s.mu.Unlock()
	if !errors.Is(err, ErrManualBusy) {
		t.Fatalf("held writer lock: %v, want busy", err)
	}
	if rows, err := s.ReadManualIntentsIfIdle(); err != nil || len(rows) != 0 {
		t.Fatalf("absent ledger: %v %v", rows, err)
	}
}
