package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
)

// Closing the browser must neither cancel the operation nor start a second one.
func TestClientDisconnectDoesNotCancelOrRepeatOperation(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("demo", "config {}"); err != nil {
		t.Fatal(err)
	}
	h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, dill.New("not-executed")), deployTimeout: time.Minute}
	var runs atomic.Int32
	started, release, finished := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	router := chi.NewRouter()
	router.Post("/stacks/{name}/up", func(w http.ResponseWriter, r *http.Request) {
		h.lifecycle(w, r, "up", false, func(ctx context.Context, _ string, _ io.Writer) error {
			runs.Add(1)
			close(started)
			<-release
			err := ctx.Err()
			finished <- err
			return err
		})
	})
	srv := httptest.NewServer(router)
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL+"/stacks/demo/up", nil)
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
