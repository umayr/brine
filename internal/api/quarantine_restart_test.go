package api

import (
	"context"
	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/secretbindings"
	"github.com/umayr/brine/internal/store"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestRestartedQuarantineBlocksLifecycleAndDelete(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	st, err := store.NewFSStore(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.Create("demo", "old"); err != nil {
		t.Fatal(err)
	}
	q, err := secretbindings.NewQuarantine(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = q.Begin(secretbindings.DeploymentID("demo")); err != nil {
		t.Fatal(err)
	}
	reopened, err := secretbindings.OpenQuarantine(root)
	if err != nil {
		t.Fatal(err)
	}
	runner := dill.New()
	runner.ConfigureQuarantine(reopened)
	fake := &fakeHostStacks{run: HostRun{Outcome: "success"}}
	h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, runner), deployTimeout: time.Second, hosts: fake, localDeploys: true}
	route := chi.NewRouteContext()
	route.URLParams.Add("name", "demo")
	request := httptest.NewRequest("POST", "/", nil).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
	w := httptest.NewRecorder()
	h.lifecycle(w, request, "up")
	if len(fake.calls) != 0 || w.Code < 400 || !strings.Contains(w.Body.String(), "quarantin") {
		t.Fatalf("lifecycle: calls=%v status=%d body=%s", fake.calls, w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	h.delete(w, httptest.NewRequest("DELETE", "/", strings.NewReader(`{"remove_containers":true}`)).WithContext(request.Context()))
	if w.Code < 400 || !strings.Contains(w.Body.String(), "quarantin") {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	if len(fake.calls) != 0 {
		t.Fatalf("delete reached the agent: %v", fake.calls)
	}
	if _, err = st.Get("demo"); err != nil {
		t.Fatal("delete changed stack", err)
	}
	if reopened.Check(secretbindings.DeploymentID("demo")) == nil {
		t.Fatal("handler lost intent")
	}
}
