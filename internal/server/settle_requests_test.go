package server

import (
	"context"
	"testing"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
)

// A request left open, as a restart leaves it, is settled from the host's
// record with no page opened and nothing sent again.
func TestOpenRequestsAreSettledByAsking(t *testing.T) {
	s, _, host, _ := hostAutomationRig(t)
	host.outcome = ""
	out, err := s.web.AutomateHostDeploy(t.Context(), "example", "ui: test", "up", "", true, nil)
	if err != nil || !out.Sent || out.Record.Final() {
		t.Fatal(out, err)
	}
	host.mu.Lock()
	host.status = "succeeded"
	host.mu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.settleRequests(ctx, 10*time.Millisecond) }()
	defer func() { cancel(); <-done }()
	deadline := time.After(10 * time.Second)
	for {
		recs := records(t, s)
		if len(recs) == 1 && recs[0].Outcome == hostdeploy.OutcomeSucceeded {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("not settled: %+v", recs)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if host.appliesNow() != 1 {
		t.Fatal("sent again", host.appliesNow())
	}
}
