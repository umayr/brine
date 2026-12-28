package server

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// Two hosts can each have a stack of one name, and access to one of them is
// none to the other.
func twins(t *testing.T, rig *proposeRig) {
	t.Helper()
	// Tests name a folder after its stack, so the second needs another.
	rig.stacks.SetNewID(func(string) store.StackID { return "app-of-h1" })
	_, err := rig.stacks.CreateFiles("h1", "app", "compose.pkl", map[string]string{"compose.pkl": "// the other host's\n"})
	testutil.OK(t, err)
}

func TestALimitedTokenHasNoAccessToTheSameNameOnAnotherHost(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	token := rig.limited("app", auth.RightDeploy, "app")
	twins(t, rig)
	for _, route := range walkRoutes(t, rig.s) {
		method, pattern, _ := strings.Cut(route, " ")
		if !strings.HasPrefix(pattern, "/api/stacks/{host}/{name}") && !strings.HasPrefix(pattern, "/web/stacks/{host}/{name}") && !strings.HasPrefix(pattern, "/stacks/{host}/{name}") {
			continue
		}
		at := func(host, name string) string {
			return routePath(strings.NewReplacer("{host}", host, "{name}", name).Replace(pattern))
		}
		answers := map[string]string{}
		for _, stack := range []string{"app", "absent"} {
			r := withToken(token, method, at("h1", stack))
			if rig.admits(r.Clone(r.Context())) {
				t.Errorf("%s of h1/%s is admitted", route, stack)
			}
			w := httptest.NewRecorder()
			rig.s.router.ServeHTTP(w, r)
			if w.Code < 300 {
				t.Errorf("%s of h1/%s is answered %d", route, stack, w.Code)
			}
			answers[stack] = w.Result().Status + w.Body.String()
		}
		if answers["app"] != answers["absent"] {
			t.Errorf("%s tells that h1 has the stack: %v", route, answers)
		}
	}
	w := httptest.NewRecorder()
	rig.s.router.ServeHTTP(w, withToken(token, "GET", "/api/stacks"))
	if body := w.Body.String(); strings.Count(body, `"name":"app"`) != 1 || strings.Contains(body, `"h1"`) {
		t.Errorf("the list: %d %s", w.Code, body)
	}
	if !rig.admits(withToken(token, "GET", "/api/stacks/local/app/containers")) {
		t.Error("its own stack is not admitted")
	}
	if rig.host.syntheticHost.sent() != 0 {
		t.Error("the host was asked")
	}
}

func TestAnAgentHasNoAccessToTheSameNameOnAnotherHost(t *testing.T) {
	t.Parallel()
	rig := newProposeRig(t)
	rig.mcpOn(allTools()...)
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app"), Logs: true})
	twins(t, rig)
	draft := draftOf("app", map[string]string{"compose.pkl": proposeRecipe(`"x"`)})
	draft["host"] = "h1"
	for _, call := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/agent/stacks/h1/app", nil},
		{"GET", "/api/agent/stacks/h1/app/logs?container=app-web", nil},
		{"POST", "/api/agent/check", draft},
		{"POST", "/api/agent/drafts", draft},
	} {
		if w := rig.do(token, call.method, call.path, call.body); w.Code != 403 && w.Code != 404 {
			t.Errorf("%s %s: %d %s", call.method, call.path, w.Code, w.Body)
		}
	}
	for tool, args := range map[string]any{
		"read_stack":  map[string]any{"host": "h1", "stack": "app"},
		"read_logs":   map[string]any{"host": "h1", "stack": "app", "container": "app-web"},
		"check_draft": draft, "save_draft": draft,
	} {
		if text, failed := rig.tool(token, tool, args); !failed || strings.Contains(text, "other host's") {
			t.Errorf("%s: %s", tool, text)
		}
	}
	if list := rig.do(token, "GET", "/api/agent/stacks", nil); strings.Contains(list.Body.String(), `"h1"`) {
		t.Error("the list", list.Body)
	}
	if w := rig.do(token, "GET", "/api/agent/stacks/local/app", nil); w.Code != 200 {
		t.Errorf("its own stack: %d %s", w.Code, w.Body)
	}
	if len(rig.host.logs) != 0 {
		t.Error("the host was asked")
	}
}
