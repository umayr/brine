package api

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/testutil"
)

func TestAdmissionHonorsEarlierRequestDeadline(t *testing.T) {
	t.Parallel()
	runner := dill.New()
	h := stackHandler{whole(t, Deps{Agent: agent.NewLocalAgent(nil, runner)})}
	unlock := runner.LockStack("demo")
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	done := make(chan bool, 1)
	go func() {
		release, ok := h.admitStack(&deadlineRecorder{httptest.NewRecorder()}, httptest.NewRequest("POST", "/", nil).WithContext(ctx), "demo")
		if ok {
			release()
		}
		done <- ok
	}()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("expired waiter admitted")
		}
	case <-time.After(time.Second):
		t.Fatal("request deadline ignored")
	}
}

func TestAdmittedLifecycleSurvivesRequestCancellation(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "demo", "old")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	called := false
	host := newDeployRig(t, st)
	host.onPlan = func(run context.Context) {
		called = true
		cancel()
		if run.Err() != nil {
			t.Error("admitted execution inherited browser cancellation")
		}
		if at, ok := run.Deadline(); !ok || time.Until(at) > time.Second {
			t.Error("execution lost deadline")
		}
	}
	h := stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, dill.New()), DeployTimeout: time.Second, Deploys: host.service})}
	route := chi.NewRouteContext()
	route.URLParams.Add("host", "local")
	route.URLParams.Add("name", "demo")
	r := httptest.NewRequest("POST", "/", nil).WithContext(context.WithValue(ctx, chi.RouteCtxKey, route))
	h.lifecycle(&deadlineRecorder{httptest.NewRecorder()}, r, "up")
	if !called {
		t.Fatal("operation was not admitted")
	}
}
