//go:build unix

package api

import (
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

func TestStackActionsPreserveExplicitOptions(t *testing.T) {
	t.Parallel()
	runner := dill.New()
	runner.ResolveStack = func(string) (store.StackID, string, error) { return "demo", "demo", nil }
	router := chi.NewRouter()
	st := newStackActionTestStore(t)
	host := newDeployRig(t, st)
	mount(t, router, Deps{Deploys: host.service, Agent: agent.NewLocalAgent(nil, runner), Stacks: st, DeployTimeout: 5 * time.Second})
	do := func(method, path, body string) *deadlineRecorder {
		w := &deadlineRecorder{httptest.NewRecorder()}
		router.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}
	// The typed name reaches the agent with the action.
	if w := do(http.MethodPost, "/api/stacks/local/demo/teardown", `{"confirm":"demo"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "[brine:done] teardown complete") {
		t.Errorf("teardown = %d %q", w.Code, w.Body.String())
	}
	// Deleting with containers asks the agent to remove them, with the name, and a
	// failure leaves the stack in place.
	host.Outcome = "failed"
	if w := do(http.MethodDelete, "/api/stacks/local/demo", `{"remove_containers":true,"confirm":"demo"}`); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), `"code":"not_deleted"`) {
		t.Errorf("delete = %d %q", w.Code, w.Body.String())
	}
	if got := strings.Join(host.calls, ","); got != "teardown:demo,down:demo" {
		t.Errorf("calls: %s", got)
	}
}
