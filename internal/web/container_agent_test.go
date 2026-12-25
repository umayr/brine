//go:build unix

package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
)

// With local deploys on, a managed container's start, stop and restart go
// through Brine's own agent for its one service, planned and applied as the
// stack's own actions are; the dill program is not run. The emergency stop
// still goes to the engine.
func TestManagedContainerActionsGoThroughTheAgent(t *testing.T) {
	h, eng := managedWebHandler(t)
	host := managedAgent(t, h)
	for i, tc := range []struct {
		name string
		h    http.HandlerFunc
	}{{"start", h.containers.containerStart}, {"stop", h.containers.containerStop}, {"restart", h.containers.containerRestart}} {
		if w := webPost(tc.h, ""); w.Code != http.StatusOK || host.Applies != i+1 {
			t.Fatalf("%s: %d %s applies=%d", tc.name, w.Code, w.Body, host.Applies)
		}
		req := host.PlanReqs[len(host.PlanReqs)-1].GetRequest()
		if req.GetAction().String() != "DEPLOY_ACTION_"+strings.ToUpper(tc.name) || strings.Join(req.GetServices(), ",") != "web" || req.GetRecipe() == nil {
			t.Fatalf("%s sent as %v", tc.name, req)
		}
	}
	if eng.directs != 0 {
		t.Fatalf("ran elsewhere: direct=%d", eng.directs)
	}
	if w := webPost(h.containers.containerStop, url.Values{"emergency": {"1"}}.Encode()); w.Code != http.StatusOK || eng.directs != 1 || host.Applies != 3 {
		t.Fatalf("emergency stop: %d direct=%d applies=%d", w.Code, eng.directs, host.Applies)
	}
}

// What the agent refuses is said as such, and nothing was sent.
func TestManagedContainerThroughTheAgentSaysWhatWasRefused(t *testing.T) {
	h, _ := managedWebHandler(t)
	host := &hosttest.DeployHost{Actions: []string{"up", "stop"}}
	enableDeploys(t, h, hosttest.Requests(&localDir{host: host}, hostdeploy.NewStore(t.TempDir())), true)
	if w := webPost(h.containers.containerStart, ""); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Nothing was sent") || host.Applies != 0 {
		t.Fatalf("an action the agent does not list: %d %s", w.Code, w.Body)
	}
	host.Refusal = &agentapi.Refusal{Reason: "stack_busy"}
	if w := webPost(h.containers.containerStop, ""); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "stack_busy") || host.Applies != 0 {
		t.Fatalf("a refused plan: %d %s", w.Code, w.Body)
	}
}

// With local deploys on, a local stack's Containers tab is what Brine's own
// agent lists for it, linked to this machine's pages; the dill program is not
// asked. An agent that cannot be reached leaves the tab unavailable, not empty.
func TestLocalStackContainersComeFromTheAgent(t *testing.T) {
	r, dir := newLocalDeployRig(t)
	id := strings.Repeat("b", 64)
	r.host.Existing = []*agentapi.Container{
		{Id: id, Name: "web-app", Image: "nginx:1", State: "running", Status: "Up 1 hour", Stack: "web", Labels: map[string]string{"dill.service": "app"}},
		{Id: strings.Repeat("c", 64), Name: "other-app", State: "running", Stack: "other"},
	}
	w := r.do("GET", "/web/stacks/web/containers", r.session, nil)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, `href="/containers/`+id) || strings.Contains(body, "/hosts/") || strings.Contains(body, "other-app") {
		t.Fatalf("containers: %d %s", w.Code, body)
	}
	// Logs are one step from the stack, and near the top where they land.
	if !strings.Contains(body, `href="/stacks/web?tab=logs&amp;service=web-app"`) || !strings.Contains(body, `data-url="/web/stacks/web/logs?container=web-app"`) {
		t.Fatalf("no way to the logs: %s", body)
	}
	dir.down = true
	if w := r.do("GET", "/web/stacks/web/containers", r.session, nil); !strings.Contains(w.Body.String(), "agent could not list the stack") {
		t.Fatalf("unreachable agent: %s", w.Body.String())
	}
}
