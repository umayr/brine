package api

import (
	"context"
	"log"
	"time"

	"github.com/umayr/brine/internal/store"
)

// OnStackDeleted sets what removes a deleted stack's schedules and triggers.
func (s *Startup) OnStackDeleted(f func(context.Context, *store.Stack) error) { s.sh.onDeleted = f }

// removeStack deletes Brine's record of a stack, then what was set to act on
// it. A trigger that could not be deleted names no stack and runs nothing; the
// Webhooks page lists it as such.
func (h *stackHandler) removeStack(ctx context.Context, stack *store.Stack) error {
	if err := h.store.Delete(stack.Name); err != nil {
		return err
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
