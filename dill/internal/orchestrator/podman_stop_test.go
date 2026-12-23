package orchestrator

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// crashLoop is a container that Podman starts again after some of its stops.
// restarts is how often it still does, on a stop or, with late, on a removal.
type crashLoop struct {
	running        bool
	restarts       int
	late           bool
	stops, removes int
	removed        bool
}

func (c *crashLoop) RoundTrip(r *http.Request) (*http.Response, error) {
	restart := func() {
		if c.restarts > 0 {
			c.restarts--
			c.running = true
		}
	}
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop"):
		c.stops++
		c.running = false
		if !c.late {
			restart()
		}
		return contextResponse(r, http.StatusNoContent, ""), nil
	case r.Method == http.MethodDelete:
		c.removes++
		if c.late {
			restart()
		}
		if c.running {
			return contextResponse(r, http.StatusInternalServerError, `{"cause":"container state improper","message":"cannot remove container loop as it is running","response":500}`), nil
		}
		c.removed = true
		return contextResponse(r, http.StatusOK, `[{"Id":"loop"}]`), nil
	case c.removed:
		return contextResponse(r, http.StatusNotFound, `{"cause":"no such container","message":"no such container","response":404}`), nil
	case c.running:
		return contextResponse(r, http.StatusOK, `{"Id":"loop","State":{"Running":true}}`), nil
	}
	return contextResponse(r, http.StatusOK, `{"Id":"loop","State":{"Running":false}}`), nil
}

func TestPodmanStopsAndRemovesACrashLoopingContainer(t *testing.T) {
	ctx := context.Background()
	t.Run("started again after a stop", func(t *testing.T) {
		engine, conn := newContextTestEngine(t, ctx)
		c := &crashLoop{restarts: 2}
		conn.Client.Transport = c
		if err := engine.StopService(ctx, "loop"); err != nil || c.running || c.stops != 3 {
			t.Fatalf("err %v, %+v", err, c)
		}
	})
	t.Run("a stop that never holds is an error", func(t *testing.T) {
		engine, conn := newContextTestEngine(t, ctx)
		c := &crashLoop{restarts: 100}
		conn.Client.Transport = c
		if err := engine.StopService(ctx, "loop"); err == nil || c.stops != podmanStopTries {
			t.Fatalf("err %v, %+v", err, c)
		}
	})
	t.Run("started again before its removal", func(t *testing.T) {
		engine, conn := newContextTestEngine(t, ctx)
		c := &crashLoop{restarts: 1, late: true}
		conn.Client.Transport = c
		if err := engine.RemoveService(ctx, "loop"); err != nil || !c.removed || c.removes != 2 {
			t.Fatalf("err %v, %+v", err, c)
		}
	})
	t.Run("another refusal is not tried again", func(t *testing.T) {
		engine, conn := newContextTestEngine(t, ctx)
		removes := 0
		conn.Client.Transport = contextTransport(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodDelete {
				removes++
				return contextResponse(r, http.StatusInternalServerError, `{"cause":"in use","message":"in use","response":500}`), nil
			}
			return contextResponse(r, http.StatusOK, `{"Id":"loop","State":{"Running":false}}`), nil
		})
		if err := engine.RemoveService(ctx, "loop"); err == nil || removes != 1 {
			t.Fatalf("err %v, %d removals", err, removes)
		}
	})
}
