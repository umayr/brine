package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
)

// Another person's waiting plan goes only from a review that said whose it is.
func TestAnothersWaitingPlanIsDiscardedOnlyKnowingWhose(t *testing.T) {
	r := newDeployRig(t)
	if err := r.handler.Stacks.SetApproval("web", true, "local"); err != nil {
		t.Fatal(err)
	}
	stack, err := r.handler.Stacks.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	rec := &hostdeploy.Record{Version: 1, RequestID: strings.Repeat("b", 32), Stack: "web", Host: "h1", State: hostdeploy.StateReviewed, PlannedBy: "sso:bob", CreatedAt: stack.CreatedAt.Add(1)}
	if err := r.handler.Deploys.Requests.Store.Save(rec); err != nil {
		t.Fatal(err)
	}
	for name, whose := range map[string][]string{"unsaid": nil, "someone else's": {"local"}} {
		body := r.post("/web/stacks/web/host/discard", url.Values{"request": {rec.RequestID}, "planned_by": whose}).Body.String()
		if _, err := r.handler.Deploys.Requests.Store.Load("web", rec.RequestID); err != nil || !strings.Contains(body, "Not discarded") || !strings.Contains(body, "bob") {
			t.Fatalf("%s: %v %s", name, err, body)
		}
	}
	body := r.post("/web/stacks/web/host/discard", url.Values{"request": {rec.RequestID}, "planned_by": {"sso:bob"}}).Body.String()
	if _, err := r.handler.Deploys.Requests.Store.Load("web", rec.RequestID); err == nil || !strings.Contains(body, "Review discarded") {
		t.Fatalf("not discarded: %v %s", err, body)
	}
}
