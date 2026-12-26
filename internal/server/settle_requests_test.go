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
	t.Parallel()
	s, _, host, _ := hostAutomationRig(t)
	host.outcome = ""
	out, err := s.deploys.Run(t.Context(), "example", "ui: test", "up", "", nil)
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

// A request that was running when Brine was upgraded has no known outcome while
// Brine refuses the agent for its version, and is settled once the agent is
// upgraded too.
func TestARequestOpenAcrossAnUpgradeWaitsForTheAgent(t *testing.T) {
	t.Parallel()
	s, _, host, _ := hostAutomationRig(t)
	host.outcome = ""
	if out, err := s.deploys.Run(t.Context(), "example", "ui: test", "up", "", nil); err != nil || !out.Sent || out.Record.Final() {
		t.Fatal(out, err)
	}
	host.status = "succeeded"
	st, err := s.Stacks.Get("example")
	if err != nil {
		t.Fatal(err)
	}
	settle := func() *hostdeploy.Record {
		s.deploys.Requests.SettleOpen(t.Context(), st.Name, st.CreatedAt)
		return records(t, s)[0]
	}

	host.refused = true
	if rec := settle(); !rec.Unresolved() || rec.Outcome == hostdeploy.OutcomeSucceeded || rec.Outcome == hostdeploy.OutcomeFailed {
		t.Fatalf("settled without the agent: %+v", rec)
	}
	if out, err := s.deploys.Run(t.Context(), "example", "ui: test", "up", "", nil); err == nil || out.Sent {
		t.Fatalf("another request was sent meanwhile: %+v", out)
	}
	host.refused = false
	if rec := settle(); rec.Outcome != hostdeploy.OutcomeSucceeded || host.appliesNow() != 1 {
		t.Fatalf("%+v applies=%d", rec, host.appliesNow())
	}
}
