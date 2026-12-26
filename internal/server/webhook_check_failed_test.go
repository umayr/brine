package server

import (
	"testing"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
)

// A deploy Dill declined over a preflight check says so; any other decline
// stays the target's.
func TestHostOutcomeKeepsAFailedCheck(t *testing.T) {
	t.Parallel()
	for reason, want := range map[hostdeploy.Reason]string{"check_failed": "check_failed", "stale_plan": "target_declined"} {
		rec := &hostdeploy.Record{State: hostdeploy.StateRecorded, Outcome: hostdeploy.OutcomeDeclined, Reason: reason}
		if _, _, effects, got := deploys.OperationOutcome(hostdeploy.AutomateResult{Record: rec}); got != want || effects != "none" {
			t.Errorf("%s: %s %s", reason, got, effects)
		}
	}
}
