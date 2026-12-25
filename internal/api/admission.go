package api

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/umayr/brine/internal/dill"
)

// Admission is cancellable; only admitted operations may detach execution.
func (h *stackHandler) admitStack(w http.ResponseWriter, r *http.Request, name string) (func(), bool) {
	return h.holdStack(w, r, name, (*dill.Runner).LockStackContext)
}

// admitRun is admitStack for an operation on the stack's host, which leaves the
// source as it is: the stack can be read meanwhile.
func (h *stackHandler) admitRun(w http.ResponseWriter, r *http.Request, name string) (func(), bool) {
	return h.holdStack(w, r, name, (*dill.Runner).RunStackContext)
}

// readStack is admitStack for a request that only reads the stack. The release
// is called as soon as the source is read, before waiting for a host.
func (h *stackHandler) readStack(w http.ResponseWriter, r *http.Request, name string) (func(), bool) {
	return h.holdStack(w, r, name, (*dill.Runner).ReadStackContext)
}

// holdStack returns a release that may be called more than once.
func (h *stackHandler) holdStack(w http.ResponseWriter, r *http.Request, name string, hold func(*dill.Runner, context.Context, string) (func(), error)) (func(), bool) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if h.agent == nil || h.agent.Dill() == nil {
		if ctx.Err() != nil {
			writeError(w, http.StatusRequestTimeout, "Request cancelled before admission")
			return nil, false
		}
		return func() {}, true
	}
	unlock, err := hold(h.agent.Dill(), ctx, name)
	if err != nil {
		writeError(w, http.StatusRequestTimeout, "Stack busy or request cancelled; no operation started")
		return nil, false
	}
	return sync.OnceFunc(unlock), true
}
