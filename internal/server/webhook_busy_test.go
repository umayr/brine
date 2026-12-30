package server

import (
	"context"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/webhooks"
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

// A host may be ready for the plan and not for what follows. The request, which
// is journaled as started by then, is sent once in the end all the same.
func TestARequestIsSentOnceItsHostTakesIt(t *testing.T) {
	t.Parallel()
	for action, sent := range map[string]agentapi.DeployAction{
		"deploy":              agentapi.DeployAction_DEPLOY_ACTION_UP,
		webhooks.ActionUpdate: agentapi.DeployAction_DEPLOY_ACTION_UP,
		webhooks.ActionBackup: agentapi.DeployAction_DEPLOY_ACTION_JOB,
		"restart":             agentapi.DeployAction_DEPLOY_ACTION_RESTART,
	} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			_, d, host, tr := hostAutomationRig(t)
			tr.Action = action
			if action == webhooks.ActionBackup {
				tr.Job = "backup"
			}
			want := 1
			if action == webhooks.ActionUpdate {
				// It updates what was deployed and runs.
				if got := run(d, webhooks.Trigger{Name: "first", StackID: tr.StackID, TargetID: tr.TargetID, Action: "deploy", Enabled: true}, "first"); got.Outcome != "success" {
					t.Fatalf("%+v", got)
				}
				host.images = &agentapi.PlanImages{Items: []*agentapi.PlannedImage{hosttest.PlannedImage(hosttest.WebImage, "app")}}
				want, host.existing = 2, []*agentapi.Container{exampleContainer("app", "running", "Up 1 hour")}
			}
			host.notReady, host.busy = 1, 1
			if action == "restart" {
				host.busy = 0 // it uploads nothing to be refused
			}
			got := run(d, tr, "late")
			if got.Status != "completed" || got.Outcome != "success" || host.applies != want || host.last.GetAction() != sent {
				t.Errorf("%+v applies=%d last=%v", got, host.applies, host.last.GetAction())
			}
			if host.notReady != 0 || host.busy != 0 {
				t.Errorf("not refused: %d not ready, %d busy", host.notReady, host.busy)
			}
		})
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
