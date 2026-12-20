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
	"github.com/umayr/brine/internal/httpx"
)

func TestStackActionsPreserveExplicitOptions(t *testing.T) {
	runner := dill.New()
	runner.ResolveStack = func(string) (string, error) { return "demo", nil }
	router := chi.NewRouter()
	fake := &fakeHostStacks{run: HostRun{Outcome: "success", RequestID: "abc"}}
	startup := MountObservingSourceSaves(router, agent.NewLocalAgent(nil, runner), newStackActionTestStore(t), nil, nil, "docker", httpx.Timeouts{}, 5*time.Second, nil)
	startup.SetHostStacks(fake)
	startup.EnableLocalDeploys()
	do := func(method, path, body string) *deadlineRecorder {
		w := &deadlineRecorder{httptest.NewRecorder()}
		router.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}
	// The typed name reaches the agent with the action.
	if w := do(http.MethodPost, "/api/stacks/demo/teardown", `{"confirm":"demo"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "[brine:done] teardown complete") {
		t.Errorf("teardown = %d %q", w.Code, w.Body.String())
	}
	// Deleting with containers asks the agent to remove them, with the name, and a
	// failure leaves the stack in place.
	fake.run = HostRun{Outcome: "failure", Reason: "execution_failed"}
	if w := do(http.MethodDelete, "/api/stacks/demo", `{"remove_containers":true,"confirm":"demo"}`); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), `"code":"not_deleted"`) {
		t.Errorf("delete = %d %q", w.Code, w.Body.String())
	}
	if got := strings.Join(fake.calls, ","); got != "teardown:demo:demo,remove:demo:demo" {
		t.Errorf("calls: %s", got)
	}
}
