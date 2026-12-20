package hostdeploy

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"testing"
	"time"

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

// A check never waits for or runs beside a request on the stack: while Brine
// holds the stack's lock, or a request has no final answer, nothing is asked.
func TestDriftPlanStandsAsideForADeploy(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	rec, err := s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	f.planReqs = nil
	var unchecked *NotCheckedError

	unlock := s.lock("web")
	done := make(chan error, 1)
	go func() { _, err := s.DriftPlan(context.Background(), rec, in.Variables); done <- err }()
	select {
	case err := <-done:
		if !errors.As(err, &unchecked) {
			t.Errorf("while locked: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the check waited for the stack's lock")
	}
	unlock()
	if !s.busy("other") && s.busy("web") {
		t.Fatal("the check kept the lock")
	}

	running := *rec
	running.RequestID, running.State = strings.Repeat("b", 32), StateSending
	if err := s.Store.Save(&running); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DriftPlan(context.Background(), rec, in.Variables); !errors.As(err, &unchecked) || !strings.Contains(err.Error(), "no final answer") {
		t.Errorf("while a request is running: %v", err)
	}
	if len(f.planReqs) != 0 {
		t.Fatalf("planned %d times", len(f.planReqs))
	}
}

// A drift check on Brine's own machine is refused by the process quarantine
// as any request is, without a log line every time a page asks.
func TestDriftPlanRefusalIsQuiet(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	in.Host = LocalHost
	rec, err := s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	s.Quarantine = func(string) error { return errors.New("quarantined") }
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	if _, err := s.DriftPlan(context.Background(), rec, in.Variables); !errors.Is(err, ErrQuarantined) {
		t.Fatalf("refusal: %v", err)
	}
	if logged.Len() != 0 {
		t.Fatalf("logged: %s", logged.String())
	}
}
