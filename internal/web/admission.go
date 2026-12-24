package web

import (
	"context"
	"net/http"
	"time"
)

// Admission is cancellable; only admitted operations may detach execution.
func (h *Handler) admitStack(w http.ResponseWriter, r *http.Request, name string) (func(), bool) {
	unlock, err := h.lockStack(r.Context(), name)
	if err != nil {
		http.Error(w, "Stack busy or request cancelled; no operation started", http.StatusRequestTimeout)
		return nil, false
	}
	return unlock, true
}

// lockStack is admitStack for a request that acts on several stacks.
func (h *Handler) lockStack(ctx context.Context, name string) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if h.agent == nil || h.agent.Dill() == nil {
		return func() {}, ctx.Err()
	}
	return h.agent.Dill().LockStackContext(ctx, name)
}
