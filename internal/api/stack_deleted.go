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

// dropSecretFiles removes them when the delete asked, before Brine's record of
// the stack goes. When it cannot, it answers and the stack is kept.
func (h *stackHandler) dropSecretFiles(w http.ResponseWriter, r *http.Request, stack *store.Stack, opts deleteOptions) bool {
	if !opts.RemoveSecretFiles {
		return true
	}
	audit.NoteOption(r.Context(), "secret-files")
	ctx, cancel := httpx.Detached(r.Context(), time.Minute)
	defer cancel()
	if h.RemoveSecretFiles(ctx, stack) == nil {
		return true
	}
	writeJSON(w, http.StatusBadGateway, map[string]string{"error": "The stack's secret files could not all be removed, so the stack was not deleted. Delete without removing them to leave them on the host.", "code": "not_deleted"})
	return false
}

// dropVersions deletes the history of a stack that was deleted.
func (h *stackHandler) dropVersions(ctx context.Context, name string) {
	ctx, cancel := httpx.Detached(ctx, time.Minute)
	defer cancel()
	if err := h.Versions.Remove(ctx, store.TmpID(name)); err != nil {
		log.Printf("stack %s was deleted, but not all of its history; delete what the history folder has of it: %v", name, err)
	}
}

// removeStack deletes Brine's record of a stack and its history, then what was set
// to act on it. A trigger that could not be deleted names no stack and runs
// nothing; the Webhooks page lists it as such.
func (h *stackHandler) removeStack(ctx context.Context, stack *store.Stack) error {
	if err := h.Stacks.Delete(stack.Name); err != nil {
		return err
	}
	h.dropVersions(ctx, stack.Name)
	// Its deploy records are of a deleted stack, not of one gone missing.
	if h.Disk.StackDeleted(stack.ID) != nil {
		log.Printf("stack %s was deleted, but its deploy records could not be marked; no image can be removed until %s is deleted from the host-deploys folder", stack.Name, stack.Name)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if h.OnDeleted(ctx, stack) != nil {
		log.Printf("stack %s was deleted, but not all of its schedules and triggers; delete them on the Webhooks page", stack.Name)
	}
	return nil
}
