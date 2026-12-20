package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/legacybroker"
	"github.com/umayr/brine/internal/store"
)

// A stack the retired broker protects is never deleted through the API, with or
// without removing its containers, and nothing reaches the agent.
func TestDeleteRefusesABrokerProtectedStack(t *testing.T) {
	for _, body := range []string{`{"remove_containers":true}`, `{"remove_containers":false}`, ``} {
		st, err := store.NewFSStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Create("demo", "x"); err != nil {
			t.Fatal(err)
		}
		runner := dill.New()
		runner.BeforeLegacyAction = func(context.Context, string) error { return legacybroker.ErrUnavailable }
		fake := &fakeHostStacks{run: HostRun{Outcome: "success"}}
		h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, runner), deployTimeout: time.Second, hosts: fake, localDeploys: true}
		route := chi.NewRouteContext()
		route.URLParams.Add("name", "demo")
		r := httptest.NewRequest("DELETE", "/", strings.NewReader(body)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		h.delete(w, r)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"broker_stack"`) || !strings.Contains(w.Body.String(), "Migrate or remove it from the Variables tab") {
			t.Errorf("body %q: %d %s", body, w.Code, w.Body.String())
		}
		if len(fake.calls) != 0 {
			t.Errorf("body %q: the agent was asked: %v", body, fake.calls)
		}
		if _, err := st.Get("demo"); err != nil {
			t.Errorf("body %q: the protected stack was deleted: %v", body, err)
		}
	}
}

// Other legacy refusals are not the broker's, and an unprotected stack still deletes.
func TestDeleteStillWorksWhenTheBrokerDoesNotProtectTheStack(t *testing.T) {
	for name, gate := range map[string]func(context.Context, string) error{
		"no gate":       nil,
		"clear":         func(context.Context, string) error { return nil },
		"another cause": func(context.Context, string) error { return errors.New("other") },
	} {
		st, err := store.NewFSStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Create("demo", "x"); err != nil {
			t.Fatal(err)
		}
		runner := dill.New()
		runner.BeforeLegacyAction = gate
		h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, runner), deployTimeout: time.Second}
		route := chi.NewRouteContext()
		route.URLParams.Add("name", "demo")
		r := httptest.NewRequest("DELETE", "/", strings.NewReader(`{"remove_containers":false}`)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		h.delete(w, r)
		if w.Code != http.StatusNoContent {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
}
