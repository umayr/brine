package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// A viewer reads the figures and the list, as a host's page allows, and is
// offered nothing to act with.
func TestAViewerReadsUsageAndIsOfferedNoAction(t *testing.T) {
	t.Parallel()
	running := func(stack string) engine.ContainerInfo {
		return engine.ContainerInfo{ID: stack + "1", Name: stack + "-web", State: "running", Stack: stack,
			Labels: map[string]string{"dill.managed": "true", "dill.stack": stack, "dill.service": "web"}}
	}
	lab, err := hosttest.NewLab(t.TempDir())
	testutil.OK(t, err)
	t.Cleanup(lab.Close)
	stacks := testutil.Stacks(t, t.TempDir())
	testutil.Create(t, stacks, "app", "// synthetic\n")
	f := newClassFixture(t)
	f.s = remake(t, f.s, func(d *Deps) {
		d.Stacks, d.Agent = stacks, agent.NewLocalAgent(hosttest.NewEngine("local", running("app")), nil)
		pairedWith(lab.Manager(), lab.Manager())(d)
	})
	_, err = lab.Pair("media", agentapi.Access_ACCESS_READ_ONLY, &hosttest.Service{Engine: hosttest.NewEngine("far", running("far")),
		Description: &agentapi.DescribeResponse{Engine: &agentapi.EngineInfo{Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER, Id: "far"}}})
	testutil.OK(t, err)
	id := lab.Manager().List()[0].ID
	viewer := f.session(t, "sso:viewer", auth.RoleViewer)
	get := func(path string) (int, string) {
		r := fixtureRequest(http.MethodGet, path, "")
		r.AddCookie(viewer.cookie)
		w := f.send(r)
		return w.Code, w.Body.String()
	}

	code, body := get("/web/usage")
	var got struct{ Stacks []struct{ Stack, CPU string } }
	if err := json.Unmarshal([]byte(body), &got); err != nil || code != http.StatusOK || len(got.Stacks) != 1 || got.Stacks[0].CPU == "" {
		t.Errorf("figures: %d %s", code, body)
	}
	code, body = get("/web/hosts/" + id + "/usage")
	if code != http.StatusOK || !strings.Contains(body, ">far-web<") {
		t.Errorf("list: %d %s", code, body)
	}
	for _, action := range []string{"<form", "<button", "hx-post", "hx-delete"} {
		if strings.Contains(body, action) {
			t.Errorf("a viewer is offered %s: %s", action, body)
		}
	}
}
