package hostdeploy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
)

// A local stack is Brine's own, as it was for the dill program: an existing
// one is never a take-over and never "not deployed by Brine", with or without
// records, while a paired host keeps both. Broker and secret labels are refused
// on a local stack on every deploy.
func TestLocalStackIsBrinesOwn(t *testing.T) {
	f := newFake()
	f.plan.GetPlan().Changes = []*agentapi.PlannedChange{{Verb: "recreate"}}
	s, in := setup(t, f)
	in.Host = LocalHost
	rec, err := s.Plan(context.Background(), in)
	if err != nil || rec.TakeOver || rec.NotDeployedByBrine {
		t.Fatalf("local up: %+v %v", rec, err)
	}
	if err := s.Store.Delete(rec); err != nil {
		t.Fatal(err)
	}
	in.Host = "h1"
	if rec, err = s.Plan(context.Background(), in); err != nil || !rec.TakeOver {
		t.Fatalf("paired up: %+v %v", rec, err)
	}
	if err := s.Store.Delete(rec); err != nil {
		t.Fatal(err)
	}
	in.Host = LocalHost
	f.containers = []*agentapi.Container{{Stack: "web", Labels: map[string]string{"dill.secret-enabled": "true"}}}
	if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrTakeOverLabel) {
		t.Fatalf("local stack with a secret label: %v", err)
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

// A workspace deploy keeps the retained revision it was made from, unless the
// files moved while the archive was read, and says when it was sent.
func TestRecordKeepsTheRetainedRevisionAndWhenItWasSent(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	rev := strings.Repeat("a", 64)
	in.Source.Revision = rev
	same := true
	in.Source.Verify = func() bool { return same }
	rec, err := s.Plan(context.Background(), in)
	if err != nil || rec.Revision != rev || rec.Source != "workspace" || rec.SentAt != nil {
		t.Fatalf("plan: %+v %v", rec, err)
	}
	f.apply = &applyStream{msgs: []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: result(OutcomeSucceeded, "").GetResult()}}}}
	before := time.Now().UTC()
	run, err := s.Apply(context.Background(), applyIn(rec, in))
	if err != nil {
		t.Fatal(err)
	}
	wait(t, run)
	got, err := s.Store.Load("web", rec.RequestID)
	if err != nil || got.SentAt == nil || got.SentAt.Before(before) || got.Revision != rev {
		t.Fatalf("sent record: %+v %v", got, err)
	}
	same = false
	if rec, err = s.Plan(context.Background(), in); err != nil || rec.Revision != "" {
		t.Fatalf("files moved while the archive was read: %+v %v", rec, err)
	}
}
