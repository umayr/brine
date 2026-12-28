package server

import (
	"fmt"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hosts"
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
	// A host that has a stack of the name and one that has none answer alike.
	for _, at := range []string{"%s/app", "%s/app/logs?container=app-web"} {
		answers := map[string]string{}
		for _, host := range []string{"h1", "h2"} {
			w := rig.do(token, "GET", "/api/agent/stacks/"+fmt.Sprintf(at, host), nil)
			answers[host] = w.Result().Status + w.Body.String()
		}
		if answers["h1"] != answers["h2"] {
			t.Errorf("%s tells which hosts have the stack: %v", at, answers)
		}
	}
	if len(rig.host.logs) != 0 {
		t.Error("the host was asked")
	}
}

// namedHosts are paired hosts whose names a test changes, as an owner does.
type namedHosts struct {
	hosts.Directory
	names map[string]string
}

func (d namedHosts) Get(id string) (hosts.Host, bool) {
	name, ok := d.names[id]
	return hosts.Host{ID: id, Name: name, Connected: true}, ok
}

func (d namedHosts) List() []hosts.Host {
	var out []hosts.Host
	for _, id := range slices.Sorted(maps.Keys(d.names)) {
		host, _ := d.Get(id)
		out = append(out, host)
	}
	return out
}

// A token's limit is to a stack, not to an address: it keeps it when the host is
// renamed, and gains nothing on a host that takes the old name.
func TestALimitedTokenKeepsItsStackWhenTheHostIsRenamed(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	twins(t, rig)
	names := map[string]string{"h1": "edge", "h2": "spare"}
	rig.s = remake(t, rig.s, func(d *Deps) {
		d.Hosts.Paired, d.Pairing = namedHosts{names: names}, struct{ hosts.Pairing }{}
	})
	token := rig.limited("app", auth.RightDeploy, "app-of-h1")
	rig.stacks.SetNewID(func(string) store.StackID { return "app-of-h2" })
	_, err := rig.stacks.CreateFiles("h2", "app", "compose.pkl", map[string]string{"compose.pkl": "// a third\n"})
	testutil.OK(t, err)
	reaches := func(want string) {
		t.Helper()
		for _, at := range []string{"local", "edge", "spare", "attic", "h1", "h2"} {
			got := rig.admits(withToken(token, "GET", "/api/stacks/"+at+"/app/containers"))
			if got != (at == want || at == "h1") {
				t.Errorf("%s/app is admitted: %v", at, got)
			}
		}
	}
	reaches("edge")
	names["h1"], names["h2"] = "attic", "edge"
	reaches("attic")
}
