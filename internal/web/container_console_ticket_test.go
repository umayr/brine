package web

import (
	"context"
	"encoding/base64"
	"sync"
	"testing"
	"time"
)

func TestConsoleLaunchGateMismatchesAndReuse(t *testing.T) {
	t.Parallel()
	var g consoleLaunchGate
	now := time.Unix(100, 0)
	ticket, ok := g.issue("container", "session", now)
	if !ok {
		t.Fatal("issue failed")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(ticket)
	if err != nil || len(decoded) != 32 {
		t.Fatal("ticket is not 32 raw URL-encoded bytes")
	}
	for _, args := range [][3]string{
		{"wrong", "container", "session"},
		{ticket, "other", "session"},
		{ticket, "container", "other"},
	} {
		if release, ok := g.claim(args[0], args[1], args[2], now); ok || release != nil {
			t.Fatal("mismatched claim accepted")
		}
	}
	release, ok := g.claim(ticket, "container", "session", now)
	if !ok {
		t.Fatal("owner claim failed")
	}
	if _, ok := g.claim(ticket, "container", "session", now); ok {
		t.Fatal("ticket reused")
	}
	if _, ok := g.issue("container", "session", now); ok {
		t.Fatal("issued while active")
	}
	release()
	next, ok := g.issue("container", "session", now)
	if !ok {
		t.Fatal("issue after release failed")
	}
	nextRelease, ok := g.claim(next, "container", "session", now)
	if !ok {
		t.Fatal("second claim failed")
	}
	release() // A stale double release must not free the new attachment.
	if _, ok := g.issue("container", "session", now); ok {
		t.Fatal("stale release freed active attachment")
	}
	nextRelease()
	nextRelease()
	if _, ok := g.issue("container", "session", now); !ok {
		t.Fatal("issue after double release failed")
	}
}

func TestConsoleLaunchGateConcurrentClaim(t *testing.T) {
	t.Parallel()
	var g consoleLaunchGate
	now := time.Unix(100, 0)
	ticket, ok := g.issue("container", "session", now)
	if !ok {
		t.Fatal("issue failed")
	}
	start := make(chan struct{})
	results := make(chan bool, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, ok := g.claim(ticket, "container", "session", now)
			results <- ok
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	wins := 0
	for ok := range results {
		if ok {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("got %d successful claims, want 1", wins)
	}
}

func TestConsoleLaunchGateExpiry(t *testing.T) {
	t.Parallel()
	var g consoleLaunchGate
	now := time.Unix(100, 0)
	ticket, ok := g.issue("container", "session", now)
	if !ok {
		t.Fatal("issue failed")
	}
	if _, ok := g.issue("other", "other", now.Add(consoleLaunchTTL-time.Nanosecond)); ok {
		t.Fatal("issued while pending")
	}
	if _, ok := g.claim(ticket, "container", "session", now.Add(consoleLaunchTTL)); ok {
		t.Fatal("accepted at expiry")
	}
	ticket, ok = g.issue("container", "session", now)
	if !ok {
		t.Fatal("expired claim did not free capacity")
	}
	if _, ok := g.issue("other", "other", now.Add(consoleLaunchTTL)); !ok {
		t.Fatal("expired pending launch did not free capacity")
	}
	if _, ok := g.claim(ticket, "container", "session", now.Add(consoleLaunchTTL)); ok {
		t.Fatal("old ticket accepted")
	}
}

// A ticket dies with the session that was given it: signed out, disabled or
// lowered. It no longer holds the gate either.
func TestConsoleTicketDiesWithItsSession(t *testing.T) {
	t.Parallel()
	var g consoleLaunchGate
	now := time.Now()
	session, end := context.WithCancel(context.Background())
	ticket, ok := g.issueFor(session, "container", "session", now)
	if !ok {
		t.Fatal("no ticket")
	}
	end()
	if _, ok := g.claim(ticket, "container", "session", now); ok {
		t.Fatal("claimed after the session ended")
	}
	session, end = context.WithCancel(context.Background())
	if _, ok := g.issueFor(session, "container", "session", now); !ok {
		t.Fatal("no ticket")
	}
	end()
	if _, ok := g.issue("other", "other", now); !ok {
		t.Fatal("a dead ticket still holds the gate")
	}
}

func (g *consoleLaunchGate) issue(containerID, sessionBinding string, now time.Time) (string, bool) {
	return g.issueFor(context.Background(), containerID, sessionBinding, now)
}
