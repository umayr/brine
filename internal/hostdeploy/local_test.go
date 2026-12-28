package hostdeploy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/testutil"
)

// A local stack is Brine's own, as it was for the dill program: an existing
// one is never a take-over and never "not deployed by Brine", with or without
// records, while a paired host keeps both. Broker and secret labels are refused
// on a local stack on every deploy.
func TestLocalStackIsBrinesOwn(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.plan.GetPlan().Changes = []*agentapi.PlannedChange{{Verb: "recreate"}}
	s, in := setup(t, f)
	in.Host = LocalHost
	rec, err := s.Plan(context.Background(), in)
	if err != nil || rec.TakeOver || rec.NotDeployedByBrine {
		t.Fatalf("local up: %+v %v", rec, err)
	}
	testutil.OK(t, s.Store.Delete(rec))
	in.Host = "h1"
	if rec, err = s.Plan(context.Background(), in); err != nil || !rec.TakeOver {
		t.Fatalf("paired up: %+v %v", rec, err)
	}
	testutil.OK(t, s.Store.Delete(rec))
	in.Host = LocalHost
	f.containers = []*agentapi.Container{{Stack: "web", Labels: map[string]string{"dill.secret-enabled": "true"}}}
	if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrTakeOverLabel) {
		t.Fatalf("local stack with a secret label: %v", err)
	}
}

// Secret files a local stack deploys through its own agent are the local
// target's, the same records the dill program kept.
func TestLocalSecretsUseTheLocalTarget(t *testing.T) {
	t.Parallel()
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
	stacks := testutil.Stacks(t, dataDir)
	testutil.Create(t, stacks, "web", "value = 1\n")
	records := secretfiles.NewStore(dataDir, stacks)
	s.Secrets = secretfiles.NewManager(records)
	testutil.OK(t, records.Submitted("web", secretfiles.LocalTarget, rec.RequestID, []secretfiles.Requirement{{Name: "db", Mode: "0400"}}))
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

// A deploy keeps the revision it was made from and says when it was sent.
func TestRecordKeepsTheRevisionAndWhenItWasSent(t *testing.T) {
	t.Parallel()
	f := newFake()
	s, in := setup(t, f)
	rev := strings.Repeat("a", 64)
	in.Source.Revision = rev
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
}

// A record keeps what its host was called, so that renaming the host does not
// change what it says.
func TestARecordKeepsItsHostsName(t *testing.T) {
	t.Parallel()
	s, in := setup(t, newFake())
	name := "nas"
	s.HostName = func(string) string { return name }
	rec, err := s.Plan(context.Background(), in)
	testutil.OK(t, err)
	name = "attic"
	records, err := s.Store.List("web")
	if err != nil || len(records) != 1 || records[0].HostName != "nas" || records[0].RequestID != rec.RequestID {
		t.Fatalf("saved records: %+v %v", records, err)
	}
}
