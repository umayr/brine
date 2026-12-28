package api

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
)

// Admission is cancellable; only admitted operations may detach execution.
func (h *stackHandler) admitStack(w http.ResponseWriter, r *http.Request, id store.StackID) (func(), bool) {
	return h.holdStack(w, r, id, (*dill.Runner).LockStackContext)
}

// admitRun is admitStack for an operation on the stack's host, which leaves the
// source as it is: the stack can be read meanwhile.
func (h *stackHandler) admitRun(w http.ResponseWriter, r *http.Request, id store.StackID) (func(), bool) {
	return h.holdStack(w, r, id, (*dill.Runner).RunStackContext)
}

// readStack is admitStack for a request that only reads the stack. The release
// is called as soon as the source is read, before waiting for a host.
func (h *stackHandler) readStack(w http.ResponseWriter, r *http.Request, id store.StackID) (func(), bool) {
	return h.holdStack(w, r, id, (*dill.Runner).ReadStackContext)
}

// holdStack returns a release that may be called more than once.
func (h *stackHandler) holdStack(w http.ResponseWriter, r *http.Request, id store.StackID, hold func(*dill.Runner, context.Context, store.StackID) (func(), error)) (func(), bool) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	unlock, err := hold(h.Agent.Dill(), ctx, id)
	if err != nil {
		writeError(w, http.StatusRequestTimeout, "Stack busy or request cancelled; no operation started")
		return nil, false
	}
	return sync.OnceFunc(unlock), true
}
