package web

import (
	"time"

	"github.com/umayr/brine/internal/store"
)

// LocalInventory is what Brine found, when it started, about the stacks on this
// machine that Brine's own agent refuses or handles differently from the dill
// program. It is kept in memory and found again at every start.
type LocalInventory struct {
	Checked  time.Time
	Findings []LocalInventoryFinding
	// Unchecked names the checks that could not run, in fixed words.
	Unchecked []string
}

// LocalInventoryFinding is one stack's finding: what happens and what fixes it,
// in fixed words with names only, never a value.
type LocalInventoryFinding struct {
	Stack string
	// Kind is refused (the agent refuses to plan or deploy it) or differs (it
	// fails where the dill program passed).
	Kind   string
	Reason string
	Fix    string
}

// NoteLocalInventory keeps what the inventory found at startup.
func (h *Handler) NoteLocalInventory(inv LocalInventory) {
	h.localInventoryMu.Lock()
	defer h.localInventoryMu.Unlock()
	h.localInventory = &inv
}

// localInventoryView is the inventory as the stack list shows it, nil when there
// is nothing to show or local stacks don't deploy through Brine's own agent.
func (h *Handler) localInventoryView() *LocalInventory {
	if !h.localDeployOn() {
		return nil
	}
	h.localInventoryMu.Lock()
	defer h.localInventoryMu.Unlock()
	if h.localInventory == nil || (len(h.localInventory.Findings) == 0 && len(h.localInventory.Unchecked) == 0) {
		return nil
	}
	inv := *h.localInventory
	return &inv
}

// localInventoryFor is what the inventory found for a local stack, with when it
// looked.
func (h *Handler) localInventoryFor(stack *store.Stack) ([]LocalInventoryFinding, time.Time) {
	if stack.Host != "" {
		return nil, time.Time{}
	}
	inv := h.localInventoryView()
	if inv == nil {
		return nil, time.Time{}
	}
	var found []LocalInventoryFinding
	for _, f := range inv.Findings {
		if f.Stack == stack.Name {
			found = append(found, f)
		}
	}
	return found, inv.Checked
}
