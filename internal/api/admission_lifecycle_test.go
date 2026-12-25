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
	"github.com/umayr/brine/internal/store"
)

func TestAdmissionHonorsEarlierRequestDeadline(t *testing.T) {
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
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("demo", "old"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	called := false
	fake := &fakeHostStacks{run: HostRun{Outcome: "success", RequestID: "abc"}}
	fake.onRun = func(r *http.Request) {
		called = true
		cancel()
		if r.Context().Err() != nil {
			t.Error("admitted execution inherited browser cancellation")
		}
		if _, ok := r.Context().Deadline(); !ok {
			t.Error("execution lost deadline")
		}
	}
	h := stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, dill.New()), DeployTimeout: time.Second, Deploys: fake})}
	route := chi.NewRouteContext()
	route.URLParams.Add("name", "demo")
	r := httptest.NewRequest("POST", "/", nil).WithContext(context.WithValue(ctx, chi.RouteCtxKey, route))
	h.lifecycle(&deadlineRecorder{httptest.NewRecorder()}, r, "up")
	if !called {
		t.Fatal("operation was not admitted")
	}
}
