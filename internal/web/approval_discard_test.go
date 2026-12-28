package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/testutil"
)

// Another person's waiting plan goes only from a review that said whose it is.
func TestAnothersWaitingPlanIsDiscardedOnlyKnowingWhose(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	testutil.OK(t, r.handler.Stacks.SetApproval("web", true, "local"))
	stack, err := r.handler.Stacks.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	rec := &hostdeploy.Record{Version: 1, RequestID: strings.Repeat("b", 32), Stack: "web", StackID: "web", Host: "h1", State: hostdeploy.StateReviewed, PlannedBy: "sso:bob", CreatedAt: stack.CreatedAt.Add(1)}
	testutil.OK(t, r.handler.Deploys.Requests.Store.Save(rec))
	for name, whose := range map[string][]string{"unsaid": nil, "someone else's": {"local"}} {
		body := r.post("/web/stacks/local/web/host/discard", url.Values{"request": {rec.RequestID}, "planned_by": whose}).Body.String()
		if _, err := r.handler.Deploys.Requests.Store.Load("web", rec.RequestID); err != nil || !strings.Contains(body, "Not discarded") || !strings.Contains(body, "bob") {
			t.Fatalf("%s: %v %s", name, err, body)
		}
	}
	w := r.post("/web/stacks/local/web/host/discard", url.Values{"request": {rec.RequestID}, "planned_by": {"sso:bob"}})
	if _, err := r.handler.Deploys.Requests.Store.Load("web", rec.RequestID); err == nil || w.Code != 204 || w.Header().Get("HX-Trigger") != "brine:plan-discarded" {
		t.Fatalf("not discarded: %v %d %s", err, w.Code, w.Body)
	}
}
