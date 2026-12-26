package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/testutil"
)

func TestCancelledQueuedLifecycleDoesNotExecute(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "demo", "old")
	runner := dill.New()
	fake := &fakeHostStacks{run: HostRun{Outcome: "success"}}
	h := stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, runner), DeployTimeout: time.Second, Deploys: fake})}
	unlock := runner.LockStack("demo")
	defer unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	route := chi.NewRouteContext()
	route.URLParams.Add("name", "demo")
	r := httptest.NewRequest("POST", "/", nil).WithContext(context.WithValue(ctx, chi.RouteCtxKey, route))
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.lifecycle(w, r, "up")
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancelled request still waits behind stack lock")
	}
	if len(fake.calls) != 0 || w.Code != http.StatusRequestTimeout {
		t.Fatalf("calls=%v status=%d", fake.calls, w.Code)
	}
	if w.Header().Get("Content-Type") != "application/json" {
		t.Fatal("API admission error is not JSON")
	}
}
