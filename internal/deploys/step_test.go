package deploys

import (
	"errors"
	"slices"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
)

// asked are the rollbacks of the plans the host was asked for.
func (r *rig) asked() (out []bool) {
	for _, req := range r.host.PlanReqs {
		out = append(out, req.GetRequest().GetRollback())
	}
	return out
}

// Dill refuses to roll back some recipes. A step's plan is then made once more
// without, and its record says so.
func TestPlanStepPlansWithoutARefusedRollback(t *testing.T) {
	for action, want := range map[hostdeploy.Action][]bool{
		hostdeploy.ActionUp: {true, false},
		// The first is the plan that finds what to pull.
		hostdeploy.ActionUpdate: {false, true, false},
	} {
		r := newRig(t)
		r.host.RunsTwoImages(hosttest.NewImage())
		r.host.RollbackRefusal = "the project has a pre-deploy job"
		got, err := r.PlanStep(t.Context(), "web", "admin", action)
		if err != nil || got.Record.Rollback() || !slices.Equal(r.asked(), want) || r.saved(t) != 1 {
			t.Errorf("%s: %+v %v asked %v saved %d", action, got.Record, err, r.asked(), r.saved(t))
		}
		pulls := 0
		if action == hostdeploy.ActionUpdate {
			pulls = 2 // one of each image
		}
		if len(r.host.Pulled) != pulls {
			t.Errorf("%s pulled %d times", action, len(r.host.Pulled))
		}
	}
}

// A refusal that stays without rollback is not over it, and is the one told. No
// other refusal is asked about twice.
func TestPlanStepKeepsARefusalThatIsNotOverRollback(t *testing.T) {
	for reason, plans := range map[string]int{"unsupported": 2, "evaluation_failed": 1} {
		r := newRig(t)
		r.host.OnPlan = func() {
			detail := "first"
			if len(r.host.PlanReqs) > 1 {
				detail = "second"
			}
			r.host.Refusal = &agentapi.Refusal{Reason: reason, Detail: detail}
		}
		_, err := r.PlanStep(t.Context(), "web", "admin", hostdeploy.ActionUp)
		var refused *hostdeploy.Refused
		if !errors.As(err, &refused) || refused.Refusal.GetDetail() != "first" || len(r.host.PlanReqs) != plans || r.saved(t) != 0 {
			t.Errorf("%s: %v after %d plans", reason, err, len(r.host.PlanReqs))
		}
	}
}

// A restart has no rollback to drop, so its refusal stands.
func TestPlanStepAsksARestartOnce(t *testing.T) {
	r := newRig(t)
	r.host.Refusal = &agentapi.Refusal{Reason: "unsupported"}
	if _, err := r.PlanStep(t.Context(), "web", "admin", hostdeploy.ActionRestart); hostdeploy.ReasonOf(err) != hostdeploy.ReasonUnsupported || len(r.host.PlanReqs) != 1 {
		t.Fatal(err, len(r.host.PlanReqs))
	}
}
