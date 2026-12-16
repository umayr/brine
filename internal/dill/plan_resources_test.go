package dill

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// The fixture is Brine's own, not a Dill golden: the shape of Dill 0.22.0's
// plan.RenderJSON output with a volume, a network, a hook and one service.
func TestPlanDecodesResourcesAndHooks(t *testing.T) {
	raw, err := os.ReadFile("testdata/brine-resources-hooks-plan-not-a-dill-golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var plan PlanResult
	if err := json.Unmarshal(raw, &plan); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(plan.Volumes, []ResourceAction{{"shop_data", "create managed"}}) ||
		!reflect.DeepEqual(plan.Networks, []ResourceAction{{"shop_backend", "create managed internal"}}) ||
		!reflect.DeepEqual(plan.Hooks, []HookStep{{"beforeUp", "migrate", []string{"web"}}}) {
		t.Fatalf("plan = %+v", plan)
	}
	if got := plan.ChangeCount(); got != 3 { // hooks do not count
		t.Fatalf("change count = %d", got)
	}
}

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
