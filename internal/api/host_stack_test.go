package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/planstate"
	"github.com/umayr/brine/internal/store"
)

// A stack that deploys to a host is never operated on this machine instead.
func TestHostStackIsNeverRunLocally(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("demo", "x"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHost("demo", "h1"); err != nil {
		t.Fatal(err)
	}
	h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, dill.New("unused")), deployTimeout: time.Second}
	request := func(body string) *httptest.ResponseRecorder {
		route := chi.NewRouteContext()
		route.URLParam("name")
		route.URLParams.Add("name", "demo")
		r := httptest.NewRequest("POST", "/", strings.NewReader(body)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		switch body {
		case "teardown":
			r = httptest.NewRequest("POST", "/", strings.NewReader(`{"confirm":"demo"}`)).WithContext(r.Context())
			h.teardown(w, r)
		case "delete":
			r = httptest.NewRequest("DELETE", "/", strings.NewReader(`{"remove_containers":true}`)).WithContext(r.Context())
			h.delete(w, r)
		case "delete-keep":
			r = httptest.NewRequest("DELETE", "/", strings.NewReader(`{"remove_containers":false}`)).WithContext(r.Context())
			h.delete(w, r)
		case "plan":
			h.plan(w, r)
		default:
			h.lifecycle(w, r, body, false, func(context.Context, string, io.Writer) error {
				t.Errorf("%s ran on this machine", body)
				return nil
			})
		}
		return w
	}
	for _, action := range []string{"up", "down", "stop", "start", "restart", "teardown", "delete", "delete-keep", "plan"} {
		if w := request(action); w.Code != 409 || !strings.Contains(w.Body.String(), "Nothing was run on this machine") {
			t.Errorf("%s: %d %s", action, w.Code, w.Body.String())
		}
	}
	if _, err := st.Get("demo"); err != nil {
		t.Fatalf("the stack was deleted: %v", err)
	}
}

// Git auto-deploy is paused, so a host stack cannot have it. The refusal says why.
func TestHostStackRefusesGitAutoDeployWithAReason(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, _ := st.RepoDir("g")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateFromGit("g", &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHost("g", "h1"); err != nil {
		t.Fatal(err)
	}
	h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, dill.New("unused")), deployTimeout: time.Second}
	route := chi.NewRouteContext()
	route.URLParams.Add("name", "g")
	r := httptest.NewRequest("PATCH", "/", strings.NewReader(`{"auto_deploy":true}`)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
	w := httptest.NewRecorder()
	h.gitUpdateSource(w, r)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "not available for host stacks") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

type fakeHostStacks struct {
	calls []string
	run   HostRun
}

func (f *fakeHostStacks) Run(_ *http.Request, stack, actor, action string) HostRun {
	f.calls = append(f.calls, action+":"+stack)
	return f.run
}

// Up, down and stop of a host stack go to the host, and nothing else does.
func TestHostStackLifecycleGoesToTheHostAndNothingElseDoes(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("demo", "x"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHost("demo", "h1"); err != nil {
		t.Fatal(err)
	}
	fake := &fakeHostStacks{run: HostRun{Outcome: "success", RequestID: "abc"}}
	h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, dill.New("unused")), deployTimeout: time.Second, hosts: fake}
	do := func(action string, header map[string]string) *httptest.ResponseRecorder {
		route := chi.NewRouteContext()
		route.URLParams.Add("name", "demo")
		r := httptest.NewRequest("POST", "/", nil).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		for k, v := range header {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.lifecycle(w, r, action, false, func(context.Context, string, io.Writer) error {
			t.Errorf("%s ran on this machine", action)
			return nil
		})
		return w
	}
	for _, action := range []string{"up", "down", "stop"} {
		if w := do(action, nil); w.Code != 200 || !strings.Contains(w.Body.String(), "[brine:done] "+action+" complete") {
			t.Errorf("%s: %d %s", action, w.Code, w.Body.String())
		}
	}
	if got := strings.Join(fake.calls, ","); got != "up:demo,down:demo,stop:demo" {
		t.Fatalf("calls: %s", got)
	}
	// Start and restart wait for the host to offer them; teardown and the rest are
	// refused as before.
	for _, action := range []string{"start", "restart"} {
		if w := do(action, nil); w.Code != 409 || len(fake.calls) != 3 {
			t.Errorf("%s: %d calls=%v", action, w.Code, fake.calls)
		}
	}
	// A plan tag cannot be checked on a host, so it is refused, not ignored.
	if w := do("up", map[string]string{planstate.Header: "tag"}); w.Code != 409 || len(fake.calls) != 3 {
		t.Errorf("plan tag: %d calls=%v", w.Code, fake.calls)
	}
	// What the host answers is reported as the local routes report theirs.
	fake.run = HostRun{Outcome: "failure", Reason: "execution_failed", RequestID: "abc"}
	if w := do("stop", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "[brine:error] stop failed") {
		t.Errorf("failure: %d %s", w.Code, w.Body.String())
	}
	fake.run = HostRun{Outcome: "unknown", Reason: "execution_unconfirmed"}
	if w := do("down", nil); !strings.Contains(w.Body.String(), "[brine:unknown] down outcome unknown") || strings.Contains(w.Body.String(), "[brine:done]") {
		t.Errorf("unknown: %s", w.Body.String())
	}
	// A refusal sends nothing and says why, with a status for each kind.
	for reason, status := range map[string]int{"stack_busy": 409, "unresolved_request": 409, "engine_mismatch": 409, "host_unavailable": 503, "admission_denied": 404} {
		fake.run = HostRun{Refused: reason}
		if w := do("stop", nil); w.Code != status || !strings.Contains(w.Body.String(), reason) || !strings.Contains(w.Body.String(), "Nothing was sent") {
			t.Errorf("%s: %d %s", reason, w.Code, w.Body.String())
		}
	}
}
