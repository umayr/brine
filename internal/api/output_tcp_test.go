package api

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/testutil"
)

func TestLifecycleNonreadingTCPClient(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "demo", "old")
	runner := dill.New()
	h := stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, runner), DeployTimeout: 5 * time.Second})}
	host := newDeployRig(t, st)
	effect := make(chan struct{})
	host.onApply = func() { close(effect) }
	h.Deploys = host.service
	joined := make(chan struct{})
	router := chi.NewRouter()
	router.Post("/api/stacks/{host}/{name}/stop", func(w http.ResponseWriter, r *http.Request) {
		defer close(joined)
		h.lifecycle(w, r, "stop")
	})
	server := httptest.NewUnstartedServer(router)
	server.Config.ConnState = func(c net.Conn, s http.ConnState) {
		if s == http.StateNew {
			if tcp, ok := c.(*net.TCPConn); ok {
				tcp.SetWriteBuffer(1024)
			}
		}
	}
	server.Start()
	defer server.Close()
	c, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if tcp, ok := c.(*net.TCPConn); ok {
		tcp.SetReadBuffer(1024)
	}
	c.SetWriteDeadline(time.Now().Add(time.Second))
	if _, err = io.WriteString(c, "POST /api/stacks/local/demo/stop HTTP/1.1\r\nHost: synthetic\r\nContent-Length: 0\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	// Deliberately never read response headers or body.
	select {
	case <-effect:
	case <-time.After(2 * time.Second):
		t.Fatal("operation stalled behind TCP observer")
	}
	select {
	case <-joined:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not join bounded output")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	release, err := runner.LockStackContext(ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	release()
}
