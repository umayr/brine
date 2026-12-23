package web

import (
	"context"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// The review of an automatic plan says who last changed the files.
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
	for by, want := range map[string]string{"": "not recorded", "sso:bob": "bob", "local": "the local owner"} {
		v := h.approvalOf(context.Background(), &hostdeploy.Record{Stack: "web", PlannedBy: hostdeploy.AutomaticPlanner, SourceBy: by})
		if v == nil || v.ChangedBy != want {
			t.Errorf("%q: %+v", by, v)
		}
	}
	if v := h.approvalOf(context.Background(), &hostdeploy.Record{Stack: "web", PlannedBy: "sso:bob", SourceBy: "local"}); v == nil || v.ChangedBy != "" {
		t.Errorf("a person's plan: %+v", v)
	}
}
