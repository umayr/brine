package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/testutil"
)

// Closing the browser must neither cancel the operation nor start a second one.
func TestClientDisconnectDoesNotCancelOrRepeatOperation(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "demo", "")
	var runs atomic.Int32
	started, release, finished := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	host := newDeployRig(t, st)
	host.onPlan = func(ctx context.Context) {
		runs.Add(1)
		close(started)
		<-release
		finished <- ctx.Err()
	}
	h := stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, dill.New()), DeployTimeout: time.Minute, Deploys: host.service})}
	router := chi.NewRouter()
	router.Post("/stacks/{host}/{name}/up", func(w http.ResponseWriter, r *http.Request) {
		h.lifecycle(w, r, "up")
	})
	srv := httptest.NewServer(router)
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL+"/stacks/local/demo/up", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if res, err := srv.Client().Do(req); err == nil {
			res.Body.Close()
		}
	}()
	<-started
	cancel()
	<-done
	// Give the server time to observe the closed connection before the operation ends.
	time.Sleep(100 * time.Millisecond)
	close(release)
	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("operation context cancelled by client disconnect: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("operation did not finish")
	}
	if runs.Load() != 1 {
		t.Fatalf("operation ran %d times", runs.Load())
	}
}
