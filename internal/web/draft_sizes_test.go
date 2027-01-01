package web

import (
	"testing"

	"github.com/umayr/brine/internal/agentapi"
)

// The owner's review says a memory limit as a plan does.
func TestAReviewSaysMemoryInUnits(t *testing.T) {
	changes, _ := draftChanges(&agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{{Verb: "recreate", Resource: &agentapi.DeployResource{Kind: "container", Name: "web"},
		Fields: []*agentapi.PlannedField{{Name: "memLimit", Before: "268435456", After: "536870912"}}}}})
	if len(changes) != 1 || len(changes[0].Fields) != 1 {
		t.Fatalf("%+v", changes)
	}
	if f := changes[0].Fields[0]; f.Before != "256 MiB" || f.After != "512 MiB" || f.AfterExact != "536870912 bytes" {
		t.Errorf("%+v", f)
	}
}
