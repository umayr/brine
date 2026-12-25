package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
)

// The API's update is the page's two steps: a pull that saves a plan, then that
// plan applied by ID. Neither runs anything without what it needs.
func TestUpdateIsTwoSteps(t *testing.T) {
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
	h := stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, dill.New()), Deploys: fake, DeployTimeout: time.Second})}
	call := func(handler http.HandlerFunc, body string) *httptest.ResponseRecorder {
		route := chi.NewRouteContext()
		route.URLParams.Add("name", "demo")
		r := httptest.NewRequest("POST", "/", strings.NewReader(body)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		handler(w, r)
		return w
	}
	for _, body := range []string{"", "{}", `{"request":""}`, `{"request":"abc","extra":1}`} {
		if w := call(h.updateApply, body); w.Code != 400 {
			t.Errorf("apply %q: %d", body, w.Code)
		}
	}
	// Credentials without a browser session are refused before anything is pulled.
	if w := call(h.updatePull, `{"credentials":[{"registry":"r.example.com","username":"u","password":"synthetic-token"}]}`); w.Code != 403 || strings.Contains(w.Body.String(), "synthetic-token") || len(fake.calls) != 0 {
		t.Fatalf("credentials: %d %s %v", w.Code, w.Body.String(), fake.calls)
	}
	if w := call(h.updatePull, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"request_id":"abc"`) {
		t.Fatalf("pull: %d %s", w.Code, w.Body.String())
	}
	if w := call(h.updateApply, `{"request":"abc"}`); w.Code != 200 || !strings.Contains(w.Body.String(), "update complete") {
		t.Fatalf("apply: %d %s", w.Code, w.Body.String())
	}
	if strings.Join(fake.calls, " ") != "update/pull:demo:0 update:demo:abc" {
		t.Fatalf("calls: %v", fake.calls)
	}
	fake.run = HostRun{Refused: "pull_failed: nginx:1"}
	if w := call(h.updatePull, ""); w.Code != 409 || !strings.Contains(w.Body.String(), "nginx:1") {
		t.Fatalf("failed pull: %d %s", w.Code, w.Body.String())
	}
}
