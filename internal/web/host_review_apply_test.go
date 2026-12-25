package web

import (
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

func renderReview(t *testing.T, r *deployRig, action hostdeploy.Action, takeOver bool, plan *agentapi.DeployPlan) string {
	t.Helper()
	raw, err := protojson.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	rec := &hostdeploy.Record{Version: 1, RequestID: strings.Repeat("b", 32), Stack: "web", Host: "h1", State: hostdeploy.StateReviewed, Action: action, TakeOver: takeOver, Plan: raw}
	d, err := reviewView(t.Context(), r.handler, rec, "")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r.handler.renderPartial(w, httptest.NewRequest("GET", "/", nil), "host-review", d)
	return w.Body.String()
}

func change(verb, kind, name string) *agentapi.PlannedChange {
	return &agentapi.PlannedChange{Verb: verb, Resource: &agentapi.DeployResource{Kind: kind, Name: name}}
}

// A plan that changes nothing offers no apply, whatever its action; one with a
// hook to run or resources to take over still does.
func TestHostReviewWithNothingToChangeOffersNoApply(t *testing.T) {
	r := newDeployRig(t)
	quiet := []*agentapi.PlannedChange{change("none", "container", "web-app")}
	for _, action := range []hostdeploy.Action{"", hostdeploy.ActionStop, hostdeploy.ActionDown} {
		body := renderReview(t, r, action, false, &agentapi.DeployPlan{Changes: quiet})
		if strings.Contains(body, "data-host-apply-button") || !strings.Contains(body, "Nothing to apply.") || !strings.Contains(body, "/host/discard") || !strings.Contains(body, "nothing to change") {
			t.Errorf("action %q with nothing to change:\n%s", action, body)
		}
	}
	hooked := &agentapi.DeployPlan{Changes: quiet, Hooks: []*agentapi.PlannedHook{{Phase: "post-deploy", Job: "migrate"}}}
	if body := renderReview(t, r, "", false, hooked); !strings.Contains(body, "data-host-apply-button") {
		t.Errorf("a plan with a hook to run offers no apply:\n%s", body)
	}
	if body := renderReview(t, r, "", true, &agentapi.DeployPlan{Changes: quiet}); !strings.Contains(body, "data-host-apply-button") || !strings.Contains(body, `name="take_over"`) {
		t.Errorf("a take-over with no change offers no apply:\n%s", body)
	}
	if body := renderReview(t, r, hostdeploy.ActionStop, false, &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{change("stop", "container", "web-app")}}); !strings.Contains(body, "data-host-apply-button") || strings.Contains(body, "Nothing to apply.") {
		t.Errorf("a stop with a container to stop offers no apply:\n%s", body)
	}
}

// A down's review says up front that the network stays, and what removes it,
// and a network left alone is not a reason to apply.
func TestHostDownReviewMarksTheNetworkKept(t *testing.T) {
	r := newDeployRig(t)
	body := renderReview(t, r, hostdeploy.ActionDown, false, &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{change("remove", "container", "web-app"), change("remove", "network", "web")}})
	if !strings.Contains(body, "1 change · 1 kept") || !strings.Contains(body, "data-host-kept") || !strings.Contains(body, "Down keeps it.") || strings.Contains(body, "Teardown removes it.") || !strings.Contains(body, "data-host-apply-button") {
		t.Fatalf("down review:\n%s", body)
	}
	if strings.Count(body, ">remove<") != 1 {
		t.Fatalf("the network is still listed as removed:\n%s", body)
	}
	// A host whose teardown removes networks is said to.
	r.host.Deletes = true
	if body := renderReview(t, r, hostdeploy.ActionDown, false, &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{change("keep", "network", "web")}}); !strings.Contains(body, "Down keeps it. Teardown removes it.") {
		t.Fatalf("down review on a current host:\n%s", body)
	}
	only := renderReview(t, r, hostdeploy.ActionDown, false, &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{change("remove", "network", "web")}})
	if strings.Contains(only, "data-host-apply-button") || !strings.Contains(only, "data-host-kept") {
		t.Fatalf("a down that would only keep the network offers apply:\n%s", only)
	}
	// A down of a stack Brine never deployed, with only the network left, says
	// there is nothing to do rather than pointing at containers it does not list.
	raw, _ := protojson.Marshal(&agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{change("remove", "network", "web")}})
	rec := &hostdeploy.Record{Version: 1, RequestID: strings.Repeat("c", 32), Stack: "web", Host: "h1", State: hostdeploy.StateReviewed, Action: hostdeploy.ActionDown, NotDeployedByBrine: true, Plan: raw}
	d, err := reviewView(t.Context(), r.handler, rec, "")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r.handler.renderPartial(w, httptest.NewRequest("GET", "/", nil), "host-review", d)
	if foreign := w.Body.String(); !strings.Contains(foreign, "There is nothing to do on the host.") || strings.Contains(foreign, "acts on the containers listed below") {
		t.Fatalf("foreign down with nothing to do:\n%s", foreign)
	}
	// A resource the host plans to keep is kept, not a change, in any review.
	kept := renderReview(t, r, "", false, &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{change("keep", "volume", "data")}})
	if !strings.Contains(kept, "0 changes · 1 kept") || !strings.Contains(kept, "data-host-kept") || strings.Contains(kept, "data-host-apply-button") {
		t.Fatalf("keep verb:\n%s", kept)
	}
	// A deploy that keeps a network is not told to remove it by hand.
	if keptNet := renderReview(t, r, "", false, &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{change("keep", "network", "web")}}); !strings.Contains(keptNet, "data-host-kept") || strings.Contains(keptNet, "Down keeps it") {
		t.Fatalf("deploy keeping a network:\n%s", keptNet)
	}
	// A deploy that drops a network is not relabelled.
	up := renderReview(t, r, "", false, &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{change("remove", "network", "old")}})
	if strings.Contains(up, "data-host-kept") || !strings.Contains(up, "data-host-apply-button") {
		t.Fatalf("deploy review:\n%s", up)
	}
}

// A plan that changes nothing still waits for a second person, so its review
// says whose it is before anyone discards it.
func TestHostReviewWithNothingToChangeSaysWhoseItIs(t *testing.T) {
	r := newDeployRig(t)
	if err := r.handler.Stacks.SetApproval("web", true, "local"); err != nil {
		t.Fatal(err)
	}
	quiet := &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{change("none", "container", "web-app")}}
	raw, err := protojson.Marshal(quiet)
	if err != nil {
		t.Fatal(err)
	}
	rec := &hostdeploy.Record{Version: 1, RequestID: strings.Repeat("b", 32), Stack: "web", Host: "h1", State: hostdeploy.StateReviewed, PlannedBy: "sso:bob", Plan: raw}
	d, err := reviewView(t.Context(), r.handler, rec, "")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r.handler.renderPartial(w, httptest.NewRequest("GET", "/", nil), "host-review", d)
	if body := w.Body.String(); !strings.Contains(body, "Nothing to apply.") || !strings.Contains(body, "Planned by bob") {
		t.Errorf("the review does not say whose the plan is:\n%s", body)
	}
}
