package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// The API's update is the page's two steps: a pull that saves a plan, then that
// plan applied by ID. Neither runs anything without what it needs.
func TestUpdateIsTwoSteps(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "demo", "x")
	testutil.OK(t, st.SetHost("demo", "h1"))
	host := newDeployRig(t, st)
	h := stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, dill.New()), Deploys: host.service, DeployTimeout: time.Second})}
	call := func(handler http.HandlerFunc, body string) *httptest.ResponseRecorder {
		route := chi.NewRouteContext()
		route.URLParams.Add("host", "h1")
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
	if w := call(h.updatePull, `{"credentials":[{"registry":"r.example.com","username":"u","password":"synthetic-token"}]}`); w.Code != 403 || strings.Contains(w.Body.String(), "synthetic-token") || len(host.PlanReqs) != 0 {
		t.Fatalf("credentials: %d %s plans=%d", w.Code, w.Body.String(), len(host.PlanReqs))
	}
	w := call(h.updatePull, "")
	var pulled HostUpdate
	if err := json.Unmarshal(w.Body.Bytes(), &pulled); err != nil || w.Code != 200 || pulled.RequestID == "" || len(host.calls) != 0 {
		t.Fatalf("pull: %d %s", w.Code, w.Body.String())
	}
	if w := call(h.updateApply, `{"request":"`+pulled.RequestID+`"}`); w.Code != 200 || !strings.Contains(w.Body.String(), "update complete") {
		t.Fatalf("apply: %d %s", w.Code, w.Body.String())
	}
	if strings.Join(host.calls, " ") != "up:demo" {
		t.Fatalf("calls: %v", host.calls)
	}
	host.RunsTwoImages(hosttest.Unchanged())
	host.PullLines = func(string) ([]string, error) { return nil, errors.New("synthetic") }
	if w := call(h.updatePull, ""); w.Code != 409 || !strings.Contains(w.Body.String(), "web:1") {
		t.Fatalf("failed pull: %d %s", w.Code, w.Body.String())
	}
}
