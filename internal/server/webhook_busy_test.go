package server

import (
	"context"
	"testing"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
)

func TestScheduledRunSeesOtherWorkOnItsStack(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	tr.Action = "backup"
	if d.Busy(t.Context(), tr) {
		t.Fatal("busy with nothing running")
	}
	// A person's deploy, still running.
	host.gate = make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	out, err := s.deploys.Run(ctx, "example", "ui: test", "up", "", nil)
	if err != nil || !out.Sent {
		t.Fatal(out, err)
	}
	if !d.Busy(t.Context(), tr) {
		t.Fatal("a running deploy does not hold the backup")
	}
	close(host.gate)
	if _, err := s.deploys.Requests.Await(t.Context(), "example", out.Record.RequestID); err != nil {
		t.Fatal(err)
	}
	if d.Busy(t.Context(), tr) {
		t.Fatal("still busy after the deploy ended")
	}
}

func TestAHostThatCannotTakeItNowIsAskedAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		refusal  error
		sent     bool // with the refusal
		refusals int
		tries    int
		fails    bool
	}{
		{"busy", hostdeploy.ErrHostBusy, false, 2 * notReadyTries, 2*notReadyTries + 1, false},
		{"not ready for a moment", hostdeploy.ErrNotReady, false, 2, 3, false},
		{"its engine is down", hostdeploy.ErrNotReady, false, 1000, notReadyTries, true},
		{"it cannot deploy", hostdeploy.ErrNotDeployable, false, 1000, 1, true},
		{"already sent", hostdeploy.ErrNotReady, true, 1000, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tries := 0
			_, err := askAgain(t.Context(), time.Millisecond, func() (hostdeploy.AutomateResult, error) {
				if tries++; tries <= tc.refusals {
					return hostdeploy.AutomateResult{Sent: tc.sent}, tc.refusal
				}
				return hostdeploy.AutomateResult{Sent: true}, nil
			})
			if (err != nil) != tc.fails || tries != tc.tries {
				t.Fatal(tries, err)
			}
		})
	}
}
