package web

import (
	"context"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// The review of an automatic plan says who changed what it reads.
func TestAutomaticPlanSaysWhoChangedTheFiles(t *testing.T) {
	stacks, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stacks.Create("web", "// web\n"); err != nil {
		t.Fatal(err)
	}
	if err := stacks.SetApproval("web", true, "local"); err != nil {
		t.Fatal(err)
	}
	h := &Handler{store: stacks, hostDeploy: &hostdeploy.Service{}}
	for want, by := range map[string][]string{"not recorded": nil, "bob": {"sso:bob"}, "the local owner, bob": {"local", "sso:bob"}} {
		v := h.approvalOf(context.Background(), &hostdeploy.Record{Stack: "web", PlannedBy: hostdeploy.AutomaticPlanner, ChangedBy: by})
		if v == nil || v.ChangedBy != want || v.Git {
			t.Errorf("%q: %+v", by, v)
		}
	}
	if v := h.approvalOf(context.Background(), &hostdeploy.Record{Stack: "web", PlannedBy: "sso:bob", ChangedBy: []string{"local"}}); v == nil || v.ChangedBy != "" {
		t.Errorf("a person's plan: %+v", v)
	}
}
