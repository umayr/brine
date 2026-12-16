package dill

import (
	"encoding/json"
	"os"
	"testing"
)

// The fixture is Brine's own, not a Dill golden: Dill 0.22.0's plan.RenderJSON
// output for a plan holding a single restart change.
func TestRestartOnlyPlanCountsAsChange(t *testing.T) {
	raw, err := os.ReadFile("testdata/brine-restart-only-plan-not-a-dill-golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var plan PlanResult
	if err := json.Unmarshal(raw, &plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 || plan.Changes[0].Kind != "restart" || plan.Summary != (PlanSummary{Restart: 1}) || plan.ChangeCount() != 1 {
		t.Fatalf("plan = %+v, change count = %d", plan, plan.ChangeCount())
	}
}
