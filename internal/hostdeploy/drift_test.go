package hostdeploy

import (
	"context"
	"errors"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
)

// A drift plan is the deployed request again, with its snapshot and the
// variables it used, and nothing uploaded; other variables, another engine
// or a record without files are not planned at all.
func TestDriftPlanAsksForTheDeployedRequest(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	rec, err := s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	f.planReqs = nil
	plan, err := s.DriftPlan(context.Background(), rec, in.Variables)
	if err != nil || len(Drifted(plan)) != 1 || len(f.planReqs) != 1 {
		t.Fatalf("plan: %v %v %d", plan, err, len(f.planReqs))
	}
	req := f.planReqs[0].GetRequest()
	if req.GetRecipe().GetSnapshotId() != rec.SnapshotID || req.GetRecipe().GetVariables()["BRINE_VAR_A"] != "1" {
		t.Fatalf("request: %v", req)
	}

	var unchecked *NotCheckedError
	if _, err := s.DriftPlan(context.Background(), rec, map[string]string{"BRINE_VAR_A": "2"}); !errors.As(err, &unchecked) {
		t.Errorf("other variables: %v", err)
	}
	f.engine = "docker:two"
	if _, err := s.DriftPlan(context.Background(), rec, in.Variables); !errors.As(err, &unchecked) {
		t.Errorf("another engine: %v", err)
	}
	f.engine = "docker:one"
	removal := *rec
	removal.Action = ActionDown
	if _, err := s.DriftPlan(context.Background(), &removal, in.Variables); !errors.As(err, &unchecked) {
		t.Errorf("a down: %v", err)
	}
	if len(f.planReqs) != 1 {
		t.Fatalf("planned %d times", len(f.planReqs))
	}
}

func TestDriftedLeavesOutWhatChangesNothing(t *testing.T) {
	plan := &agentapi.DeployPlan{}
	for _, verb := range []string{"none", "keep", "pull", "create", "recreate", "remove"} {
		plan.Changes = append(plan.Changes, &agentapi.PlannedChange{Verb: verb})
	}
	if got := Drifted(plan); len(got) != 3 || got[0].GetVerb() != "create" {
		t.Fatalf("drifted: %v", got)
	}
}
