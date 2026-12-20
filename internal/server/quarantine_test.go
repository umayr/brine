package server

import (
	"context"
	"errors"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/secretbindings"
	"github.com/umayr/brine/internal/webhooks"
)

// A process quarantine record the dill program left before the upgrade refuses
// the stack on every path through Brine's own agent: webhooks and schedules for
// every action, stop included, and the startup secret rewrite. An error reading
// the records refuses too. Nothing reaches the agent.
func TestProcessQuarantineRefusesEveryLocalPath(t *testing.T) {
	for name, check := range map[string]func(string) error{
		"record":         func(id string) error { return errors.New("deployment " + id + " quarantined") },
		"unreadable log": func(string) error { return errors.New("quarantine records cannot be read") },
	} {
		t.Run(name, func(t *testing.T) {
			s, st, runner, _ := dispatcherServer(t)
			d := s.webhookDispatcher.(*webhookDispatcher)
			host := &syntheticHost{outcome: "succeeded", actions: []string{"up", "start", "stop", "restart", "down"}}
			s.EnableLocalAgent(host)
			stack, _ := st.Get("example")
			asked := ""
			runner.Coordinator.CheckAdmission = func(id string) error { asked = id; return check(id) }
			for _, action := range []string{"deploy", "start", "stop", "restart"} {
				webhook := webhooks.Trigger{StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: action}
				if got := run(d, webhook, "webhook-"+action); got.Status != "rejected" || got.Reason != "admission_denied" {
					t.Fatalf("webhook %s: %+v", action, got)
				}
				scheduled := webhook
				scheduled.Schedule = &webhooks.DailySchedule{At: "12:00", Zone: "UTC"}
				if got := run(d, scheduled, "schedule-"+action); got.Status != "rejected" || got.Reason != "admission_denied" {
					t.Fatalf("schedule %s: %+v", action, got)
				}
			}
			if asked != secretbindings.DeploymentID("example") {
				t.Fatalf("asked about %q", asked)
			}
			if err := s.web.RewriteSecrets(context.Background(), "example"); !errors.Is(err, hostdeploy.ErrQuarantined) {
				t.Fatalf("secret rewrite: %v", err)
			}
			if host.sent() != 0 {
				t.Fatalf("the agent was asked: plans %d, applies %d", host.plans, host.applies)
			}
		})
	}
}

// A runner whose quarantine was never configured refuses every local path too:
// a missing check is not taken for no record.
func TestUnconfiguredQuarantineRefusesEveryLocalPath(t *testing.T) {
	s, st, runner, _ := dispatcherServer(t)
	d := s.webhookDispatcher.(*webhookDispatcher)
	host := &syntheticHost{outcome: "succeeded", actions: []string{"up", "start", "stop", "restart", "down"}}
	s.EnableLocalAgent(host)
	stack, _ := st.Get("example")
	runner.Coordinator.CheckAdmission = nil
	for _, action := range []string{"deploy", "start", "stop", "restart"} {
		webhook := webhooks.Trigger{StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: action}
		if got := run(d, webhook, "webhook-"+action); got.Status != "rejected" || got.Reason != "admission_denied" {
			t.Fatalf("webhook %s: %+v", action, got)
		}
	}
	if err := s.web.RewriteSecrets(context.Background(), "example"); !errors.Is(err, hostdeploy.ErrNoQuarantine) {
		t.Fatalf("secret rewrite: %v", err)
	}
	if host.sent() != 0 {
		t.Fatalf("the agent was asked: plans %d, applies %d", host.plans, host.applies)
	}
}
