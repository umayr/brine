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

func TestBusyHostIsTriedAgain(t *testing.T) {
	t.Parallel()
	tries := 0
	_, err := retryHostBusy(t.Context(), time.Millisecond, func() (hostdeploy.AutomateResult, error) {
		if tries++; tries < 3 {
			return hostdeploy.AutomateResult{}, hostdeploy.ErrHostBusy
		}
		return hostdeploy.AutomateResult{Sent: true}, nil
	})
	if err != nil || tries != 3 {
		t.Fatal(tries, err)
	}
}
