package dill

import "testing"

func TestResourceActionsCountAsChanges(t *testing.T) {
	for action, want := range map[string]int{
		"create managed": 1, "remove managed": 1, "something new": 1,
		"reuse managed": 0, "reuse external": 0,
	} {
		resource := []ResourceAction{{"x", action}}
		for _, plan := range []PlanResult{{Volumes: resource}, {Networks: resource}} {
			if got := plan.ChangeCount(); got != want {
				t.Errorf("%q: change count = %d, want %d", action, got, want)
			}
		}
	}
}

func TestRestartOnlyPlanCountsAsChange(t *testing.T) {
	plan := PlanResult{Changes: []PlanChange{{Service: "api", Kind: "restart"}}, Summary: PlanSummary{Restart: 1}}
	if got := plan.ChangeCount(); got != 1 {
		t.Fatalf("change count = %d", got)
	}
}
