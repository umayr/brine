package web

import (
	"context"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// The review of an automatic plan says who changed what it reads.
func TestAutomaticPlanSaysWhoChangedTheFiles(t *testing.T) {
	t.Parallel()
	stacks := testutil.Stacks(t, "")
	testutil.Create(t, stacks, "web", "// web\n")
	testutil.OK(t, stacks.SetApproval("web", true, "local"))
	h := newHandler(t, Deps{Stacks: stacks})
	enableDeploys(t, h, hosttest.Requests(nil, hostdeploy.NewStore(t.TempDir())), false)
	for want, by := range map[string][]string{"not recorded": nil, "bob": {"sso:bob"}, "the local owner, bob": {"local", "sso:bob"}} {
		v := h.deploys.approvalOf(context.Background(), &hostdeploy.Record{Stack: "web", StackID: "web", PlannedBy: hostdeploy.AutomaticPlanner, ChangedBy: by})
		if v == nil || v.ChangedBy != want || v.Git {
			t.Errorf("%q: %+v", by, v)
		}
	}
	if v := h.deploys.approvalOf(context.Background(), &hostdeploy.Record{Stack: "web", StackID: "web", PlannedBy: "sso:bob", ChangedBy: []string{"local"}}); v == nil || v.ChangedBy != "" {
		t.Errorf("a person's plan: %+v", v)
	}
}

// What was approved keeps both names: who planned it and who sent it.
func TestApprovedDeployNamesBothPeople(t *testing.T) {
	t.Parallel()
	stacks := testutil.Stacks(t, "")
	h := newHandler(t, Deps{Stacks: stacks})
	enableDeploys(t, h, hosttest.Requests(nil, hostdeploy.NewStore(t.TempDir())), false)
	rec := &hostdeploy.Record{Stack: "web", StackID: "web", RequestID: "r1", Actor: "sso:alice", PlannedBy: "sso:bob", ApprovedBy: "sso:alice"}
	if v := h.deploys.recordView(rec, nil); v.PlannedBy != "bob" || v.Actor != "sso:alice" {
		t.Errorf("%+v", v)
	}
	rec.ApprovedBy = ""
	if v := h.deploys.recordView(rec, nil); v.PlannedBy != "" {
		t.Errorf("without a second person it says %q", v.PlannedBy)
	}
}

func TestTokensAreNamedInWords(t *testing.T) {
	t.Parallel()
	if got := personName("token:coding-agent"); got != "the token coding-agent" {
		t.Fatal(got)
	}
}
