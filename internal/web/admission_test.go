package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

func TestStackAdmissionCancellation(t *testing.T) {
	t.Parallel()
	runner := dill.New()
	h := newHandler(t, Deps{Agent: agent.NewLocalAgent(nil, runner)})
	unlock := runner.LockStack("demo")
	defer unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := httptest.NewRequest("POST", "/", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	done := make(chan bool, 1)
	go func() {
		release, ok := h.admitStack(w, r, "demo")
		if ok {
			release()
		}
		done <- ok
	}()
	cancel()
	select {
	case admitted := <-done:
		if admitted {
			t.Fatal("cancelled request admitted")
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled waiter retained")
	}
	if w.Code != http.StatusRequestTimeout {
		t.Fatalf("status %d", w.Code)
	}
}

// The stack's page is shown while a deploy runs, and lets go of the stack before
// it waits for the host.
func TestStackPageHoldsNothingUp(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	testutil.OK(t, r.store.SetHost("web", "h1"))
	runner := dill.New()
	r.handler.Agent = hosttest.Local(t, agent.NewLocalAgent(r.local, runner), r.handler.Stacks, t.TempDir())
	r.remake(t)
	running, err := runner.RunStackContext(t.Context(), "web")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	release, err := r.handler.holdStack(ctx, "web", (*dill.Runner).ReadStackContext)
	if err != nil {
		t.Fatal("the stack cannot be read while it is deployed")
	}
	release()
	running()

	r.host.HangDescribe = true
	shown := make(chan int, 1)
	go func() { shown <- r.do(http.MethodGet, "/stacks/local/web", r.session, nil).Code }()
	time.Sleep(500 * time.Millisecond) // the page now waits for the host
	select {
	case code := <-shown:
		t.Fatalf("the host was not waited for: %d", code)
	default:
	}
	ctx, cancel = context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	unlock, err := runner.LockStackContext(ctx, "web")
	if err != nil {
		t.Fatal("an open page keeps the stack while its host does not answer")
	}
	unlock()
	if code := <-shown; code != http.StatusOK {
		t.Fatalf("page = %d", code)
	}
}
