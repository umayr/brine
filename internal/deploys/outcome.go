package deploys

import (
	"slices"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/webhooks"
)

// OperationOutcome turns what Dill answered into the operation's words. It never
// reports more than Dill said: anything but a final outcome is unknown.
func OperationOutcome(out hostdeploy.AutomateResult) (kind string, outcome webhooks.Outcome, effects, reason string) {
	unknown := func() (string, webhooks.Outcome, string, string) {
		return "operation.outcome_unknown", "unknown", "unknown", "execution_unconfirmed"
	}
	rec := out.Record
	if rec == nil || !rec.Final() {
		return unknown()
	}
	// A rolled-back update is a failure that says the previous containers are
	// back.
	if rec.RollbackState() == hostdeploy.RolledBack {
		return "operation.completed", "failure", "unknown", "rolled_back"
	}
	switch rec.Outcome {
	case hostdeploy.OutcomeSucceeded:
		return "operation.completed", "success", "unknown", ""
	case hostdeploy.OutcomeFailed:
		return "operation.completed", "failure", "unknown", "execution_failed"
	case hostdeploy.OutcomeCancelled:
		return "operation.completed", "failure", "unknown", "cancelled"
	case hostdeploy.OutcomeDeclined:
		// A failed preflight check is one Dill word worth keeping: it says what
		// to fix. It is not retried.
		// So is "not now", which no alert is made of.
		if rec.Reason == "check_failed" || rec.Reason == host.ReasonNotNow {
			return "operation.rejected", "unavailable", "none", string(rec.Reason)
		}
		return "operation.rejected", "unavailable", "none", "target_declined"
	}
	return unknown()
}

// NothingToDo reports whether a plan runs no hook, changes nothing, jobs
// and save schedules included, and deletes no expired snapshot.
func NothingToDo(plan *agentapi.DeployPlan) bool {
	return len(plan.GetHooks()) == 0 && len(plan.GetJobs()) == 0 && len(plan.GetSaveSchedules()) == 0 && !slices.ContainsFunc(plan.GetChanges(), func(c *agentapi.PlannedChange) bool {
		return c.GetVerb() != "none" && c.GetVerb() != "keep"
	}) && !slices.ContainsFunc(plan.GetRemovals(), func(r *agentapi.PlannedRemoval) bool { return len(r.GetSnapshots()) > 0 })
}
