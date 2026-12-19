package hostdeploy

import (
	"context"
	"errors"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
)

// Brine's own agent asks LocalDeployed whether the dill program deployed the
// stack before, so such a stack is not reviewed as a take-over. A paired host
// never asks it, and an error from it is a refusal, not a take-over.
func TestLocalDeployedDecidesALocalTakeOver(t *testing.T) {
	f := newFake()
	f.plan.GetPlan().Changes = []*agentapi.PlannedChange{{Verb: "recreate"}}
	s, in := setup(t, f)
	in.Host = LocalHost
	rec, err := s.Plan(context.Background(), in)
	if err != nil || !rec.TakeOver {
		t.Fatalf("no record and no hook: %+v %v", rec, err)
	}
	if err := s.Store.Delete(rec); err != nil {
		t.Fatal(err)
	}
	asked := 0
	s.LocalDeployed = func(stack string) (bool, error) { asked++; return stack == "web", nil }
	if rec, err = s.Plan(context.Background(), in); err != nil || rec.TakeOver || asked == 0 {
		t.Fatalf("deployed by the dill program: %+v %v asked=%d", rec, err, asked)
	}
	if err := s.Store.Delete(rec); err != nil {
		t.Fatal(err)
	}
	s.LocalDeployed = func(string) (bool, error) { return false, errors.New("unreadable") }
	if _, err := s.Plan(context.Background(), in); err == nil {
		t.Fatal("planned although whether the stack was deployed could not be read")
	}
	in.Host, asked = "h1", 0
	s.LocalDeployed = func(string) (bool, error) { asked++; return true, nil }
	if rec, err = s.Plan(context.Background(), in); err != nil || !rec.TakeOver || asked != 0 {
		t.Fatalf("a paired host asked the local hook: %+v %v asked=%d", rec, err, asked)
	}
}

// Secret files a local stack deploys through its own agent are the local
// target's, the same records the dill program kept.
func TestLocalSecretsUseTheLocalTarget(t *testing.T) {
	if got := secretTarget(LocalHost); got != secretfiles.LocalTarget {
		t.Fatalf("local: %q", got)
	}
	if got := secretTarget("h1"); got != secretfiles.RemoteTarget("h1") {
		t.Fatalf("paired: %q", got)
	}
	f := newFake()
	s, in := setup(t, f)
	in.Host = LocalHost
	rec, err := s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	stacks, err := store.NewFSStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stacks.Create("web", "value = 1\n"); err != nil {
		t.Fatal(err)
	}
	records := secretfiles.NewStore(dataDir, stacks)
	s.Secrets = secretfiles.NewManager(records)
	if err := records.Submitted("web", secretfiles.LocalTarget, rec.RequestID, []secretfiles.Requirement{{Name: "db", Mode: "0400"}}); err != nil {
		t.Fatal(err)
	}
	rec.State = StateSending
	s.Store.Save(rec)
	f.status = result(OutcomeSucceeded, "")
	if _, _, err := s.Refresh(context.Background(), "web", rec.RequestID, LocalHost); err != nil {
		t.Fatal(err)
	}
	applied, err := records.Applied("web", secretfiles.LocalTarget)
	if err != nil || len(applied) != 1 || applied[0].Name != "db" {
		t.Fatalf("applied: %v %v", applied, err)
	}
}
