package web

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
)

// Admission is cancellable; only admitted operations may detach execution.
func (h *Handler) admitStack(w http.ResponseWriter, r *http.Request, id store.StackID) (func(), bool) {
	unlock, err := h.lockStack(r.Context(), id)
	if err == nil && !h.stillEdits(w, r, id) {
		unlock()
		return nil, false
	}
	return admitted(w, unlock, err)
}

// readStack is admitStack for a request that only reads the stack. The release
// is called as soon as the source is read, before waiting for a host, and may be
// called again.
func (h *Handler) readStack(w http.ResponseWriter, r *http.Request, id store.StackID) (func(), bool) {
	unlock, err := h.holdStack(r.Context(), id, (*dill.Runner).ReadStackContext)
	if err == nil {
		unlock = sync.OnceFunc(unlock)
	}
	return admitted(w, unlock, err)
}

func admitted(w http.ResponseWriter, unlock func(), err error) (func(), bool) {
	if err != nil {
		http.Error(w, "Stack busy or request cancelled; no operation started", http.StatusRequestTimeout)
		return nil, false
	}
	return unlock, true
}

// lockStack is admitStack for a request that acts on several stacks.
func (h *Handler) lockStack(ctx context.Context, id store.StackID) (func(), error) {
	return h.holdStack(ctx, id, (*dill.Runner).LockStackContext)
}

func (h *Handler) holdStack(ctx context.Context, id store.StackID, hold func(*dill.Runner, context.Context, store.StackID) (func(), error)) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return hold(h.Agent.Dill(), ctx, id)
}
