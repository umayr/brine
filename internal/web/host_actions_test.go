package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/testutil"
)

func button(t *testing.T, body, id string) string {
	t.Helper()
	i := strings.Index(body, `id="`+id+`"`)
	if i < 0 {
		t.Fatalf("no %s", id)
	}
	// An onclick's arrow is not the end of the tag.
	rest := strings.ReplaceAll(body[i:], "=>", "→")
	return rest[:strings.Index(rest, ">")]
}

// Start, restart and teardown of a host stack are offered when the host lists
// them, and each is planned on the host and reviewed before it is sent.
func TestHostStackStartRestartAndTeardownAreReviewed(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	body := r.do("GET", "/stacks/local/web", r.session, nil).Body.String()
	for id, action := range map[string]string{"host-start-button": "start", "host-restart-button": "restart", "host-teardown-button": "teardown"} {
		if b := button(t, body, id); !strings.Contains(b, `"action":"`+action+`"`) || !strings.Contains(b, "data-host-plan-button") {
			t.Fatalf("%s: %s", id, b)
		}
	}

	for i, action := range []string{"start", "restart"} {
		w := r.post("/web/stacks/local/web/host/plan", url.Values{"action": {action}})
		review := w.Body.String()
		label := strings.ToUpper(action[:1]) + action[1:]
		if w.Code != 200 || !strings.Contains(review, ">"+label+"</h2>") || !strings.Contains(review, label+" on edge") || strings.Contains(review, `name="confirm"`) {
			t.Fatalf("%s review: %d %s", action, w.Code, review)
		}
		req := r.host.PlanReqs[len(r.host.PlanReqs)-1].GetRequest()
		if req.GetAction().String() != "DEPLOY_ACTION_"+strings.ToUpper(action) || req.GetRecipe() == nil {
			t.Fatalf("%s sent as %v with recipe %v", action, req.GetAction(), req.GetRecipe())
		}
		if w := r.post("/web/stacks/local/web/host/apply", url.Values{"request": {requestID(t, review)}}); w.Code != 200 || r.host.Applies != i+1 {
			t.Fatalf("%s apply: %d applies=%d %s", action, w.Code, r.host.Applies, w.Body.String())
		}
	}
}

// A down's review says what it removes and what it keeps.
func TestHostDownSaysWhatItKeeps(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	review := r.post("/web/stacks/local/web/host/plan", url.Values{"action": {"down"}}).Body.String()
	if !strings.Contains(review, "Removes the containers of web. Keeps its images, volumes, networks and files.") {
		t.Fatalf("review: %s", review)
	}
}

// A teardown is sent only with the stack's exact name typed in the review, and
// the server checks it, whatever the page does.
func TestHostTeardownNeedsTheExactStackName(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	w := r.post("/web/stacks/local/web/host/plan", url.Values{"action": {"teardown"}})
	review := w.Body.String()
	if w.Code != 200 || !strings.Contains(review, ">Teardown</h2>") || !strings.Contains(review, `name="confirm"`) || !strings.Contains(review, "Removes the containers, images and networks of web") || !strings.Contains(review, "Keeps files, anything something else uses and all volumes") || !strings.Contains(review, "Down jobs do not run.") {
		t.Fatalf("review: %d %s", w.Code, review)
	}
	if got := r.host.PlanReqs[0].GetRequest().GetAction(); got != agentapi.DeployAction_DEPLOY_ACTION_TEARDOWN {
		t.Fatalf("planned as %v", got)
	}
	id := requestID(t, review)
	for _, typed := range []string{"", "Web", "web ", "other"} {
		w := r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}, "confirm": {typed}})
		if w.Code != 409 || w.Header().Get("X-Brine-Host-Apply") != "not-sent" || r.host.Applies != 0 || !strings.Contains(w.Body.String(), "exact name") {
			t.Fatalf("typed %q: %d %s applies=%d", typed, w.Code, w.Body.String(), r.host.Applies)
		}
	}
	// A refused confirmation leaves the review as it was, so it can still be sent.
	if w := r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}, "confirm": {"web"}}); w.Code != 200 || r.host.Applies != 1 {
		t.Fatalf("exact name: %d %s applies=%d", w.Code, w.Body.String(), r.host.Applies)
	}
}

// Start, restart and teardown use the project, so they are gated on the engine
// as deploying is; stop and down are not.
func TestHostStartRestartAndTeardownFollowTheEngineGate(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.dir.Listed[0].Description = describedAs(agentapi.EngineKind_ENGINE_KIND_PODMAN)
	testutil.Create(t, r.store, "dock", "amends \"x\"\nengine = \"docker\"\n")
	testutil.OK(t, r.store.SetHost("dock", "h1"))
	body := r.do("GET", "/stacks/local/dock", r.session, nil).Body.String()
	for _, id := range []string{"host-start-button", "host-restart-button", "host-teardown-button"} {
		if b := button(t, body, id); !strings.Contains(b, " disabled") {
			t.Fatalf("%s is not disabled on a mismatched stack: %s", id, b)
		}
	}
	for _, action := range []string{"start", "restart", "teardown"} {
		if w := r.post("/web/stacks/local/dock/host/plan", url.Values{"action": {action}}); !strings.Contains(w.Body.String(), "Engine mismatch") || len(r.host.PlanReqs) != 0 {
			t.Fatalf("%s of a mismatched stack: %s", action, w.Body.String())
		}
	}
}

// A local stack, with local deploys on, reviews start, restart and teardown
// through Brine's own agent and runs none of them on the dill program.
func TestLocalStackStartRestartAndTeardownGoThroughTheAgent(t *testing.T) {
	t.Parallel()
	r, _ := newLocalDeployRig(t)
	r.local.Add(engine.ContainerInfo{Name: "web-app", Stack: "web", State: "running"})
	body := r.page("/stacks/local/web")
	for _, id := range []string{"host-start-button", "host-restart-button", "host-teardown-button", "stack-delete-button"} {
		button(t, body, id)
	}
	for _, unwanted := range []string{"runAction('start'", "runAction('restart'", "runAction('teardown'"} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("page still offers %s", unwanted)
		}
	}
	for _, id := range []string{"host-plan-button", "host-update-button", "host-start-button", "host-stop-button", "host-restart-button", "host-down-button", "host-teardown-button"} {
		if b := button(t, body, id); !strings.Contains(b, "data-tip=") || !strings.Contains(b, "review") {
			t.Fatalf("%s does not say it is reviewed first: %s", id, b)
		}
	}
	w := r.post("/web/stacks/local/web/host/plan", url.Values{"action": {"teardown"}})
	review := w.Body.String()
	if w.Code != 200 || !strings.Contains(review, "Teardown on synthetic") || !strings.Contains(review, `name="confirm"`) {
		t.Fatalf("review: %d %s", w.Code, review)
	}
	id := requestID(t, review)
	if w := r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}}); w.Code != 409 || r.host.Applies != 0 {
		t.Fatalf("teardown without the name: %d %s", w.Code, w.Body.String())
	}
	if w := r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}, "confirm": {"web"}}); w.Code != 200 || r.host.Applies != 1 {
		t.Fatalf("teardown: %d %s", w.Code, w.Body.String())
	}
}
