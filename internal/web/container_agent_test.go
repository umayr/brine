//go:build unix

package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
)

// With local deploys on, a managed container's start, stop and restart go
// through Brine's own agent for its one service, planned and applied as the
// stack's own actions are; the dill program is not run. The emergency stop
// still goes to the engine.
func TestManagedContainerActionsGoThroughTheAgent(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	h, _ := managedWebHandler(t)
	host := &hosttest.DeployHost{}
	enableDeploys(t, h, hosttest.Requests(&localDir{host: host}, hostdeploy.NewStore(t.TempDir())), true)
	host.Refusal = &agentapi.Refusal{Reason: "stack_busy"}
	if w := webPost(h.containers.containerStop, ""); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Reason: stack busy. Nothing was sent.") || host.Applies != 0 {
		t.Fatalf("a refused plan: %d %s", w.Code, w.Body)
	}
}

// With local deploys on, a local stack's containers are what this machine's
// engine lists for it, linked to this machine's pages, also while Brine's own
// agent does not answer. An engine that does not leaves them not known, not
// empty.
func TestLocalStackContainersComeFromThisMachinesEngine(t *testing.T) {
	t.Parallel()
	r, dir := newLocalDeployRig(t)
	app, other := engine.ContainerInfo{Name: "web-app", Image: "nginx:1", State: "running", Status: "Up 1 hour", Stack: "web", Labels: map[string]string{"dill.service": "app"}},
		engine.ContainerInfo{Name: "other-app", State: "running", Stack: "other"}
	r.local.Add(app)
	r.local.Add(other)
	get := func() string {
		w := r.do("GET", "/web/stacks/synthetic/web/containers", r.session, nil)
		if w.Code != 200 {
			t.Fatalf("containers: %d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	for _, down := range []bool{false, true} {
		dir.down = down
		body := get()
		if !strings.Contains(body, `href="/containers/`+hosttest.ContainerID("web-app")) || strings.Contains(body, "/hosts/") || strings.Contains(body, "other-app") {
			t.Fatalf("agent down %v: %s", down, body)
		}
		// Logs are one step from the stack, and near the top where they land.
		if !strings.Contains(body, `href="/stacks/synthetic/web?tab=logs&amp;service=web-app"`) || !strings.Contains(body, `data-url="/web/stacks/synthetic/web/logs?container=web-app"`) {
			t.Fatalf("no way to the logs: %s", body)
		}
	}
	r.local.SetDown(true)
	if body := get(); !strings.Contains(body, "engine could not list the stack") || strings.Contains(body, "web-app") {
		t.Fatalf("engine down: %s", body)
	}
}
