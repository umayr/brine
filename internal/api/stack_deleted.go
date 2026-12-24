package api

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

// OnStackDeleted sets what removes a deleted stack's schedules and triggers.
func (s *Startup) OnStackDeleted(f func(context.Context, *store.Stack) error) { s.sh.onDeleted = f }

// OnRemoveSecretFiles sets what removes the secret files Brine wrote for a
// stack on its host.
func (s *Startup) OnRemoveSecretFiles(f func(context.Context, *store.Stack) error) {
	s.sh.removeSecrets = f
}

// dropSecretFiles removes them when the delete asked, before Brine's record of
// the stack goes. When it cannot, it answers and the stack is kept.
func (h *stackHandler) dropSecretFiles(w http.ResponseWriter, r *http.Request, stack *store.Stack, opts deleteOptions) bool {
	if !opts.RemoveSecretFiles {
		return true
	}
	audit.NoteOption(r.Context(), "secret-files")
	ctx, cancel := httpx.Detached(r.Context(), time.Minute)
	defer cancel()
	if h.removeSecrets != nil && h.removeSecrets(ctx, stack) == nil {
		return true
	}
	writeJSON(w, http.StatusBadGateway, map[string]string{"error": "The stack's secret files could not all be removed, so the stack was not deleted. Delete without removing them to leave them on the host.", "code": "not_deleted"})
	return false
}

// removeStack deletes Brine's record of a stack, then what was set to act on
// it. A trigger that could not be deleted names no stack and runs nothing; the
// Webhooks page lists it as such.
func (h *stackHandler) removeStack(ctx context.Context, stack *store.Stack) error {
	if err := h.store.Delete(stack.Name); err != nil {
		return err
	}
	// Its deploy records are of a deleted stack, not of one gone missing.
	if h.disk != nil && h.disk.StackDeleted(stack.Name) != nil {
		log.Printf("stack %s was deleted, but its deploy records could not be marked; no image can be removed until %s is deleted from the host-deploys folder", stack.Name, stack.Name)
	}
	if h.onDeleted == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if h.onDeleted(ctx, stack) != nil {
		log.Printf("stack %s was deleted, but not all of its schedules and triggers; delete them on the Webhooks page", stack.Name)
	}
	return nil
}
