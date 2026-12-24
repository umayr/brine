package host

import (
	"context"
	"slices"

	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// StorageState is what [Host.Storage] found of a marker file.
type StorageState string

const (
	StoragePresent StorageState = "present"
	StorageMissing StorageState = "missing"
	// StorageUnreadable is a read that failed or did not answer in time.
	StorageUnreadable StorageState = "unreadable"
)

// HeldStorage is one storage that containers of a stack have the marker file
// of, and so do not start without. It does not say where the storage is.
type HeldStorage struct {
	Services []string
	State    StorageState
}

// StackStorage is what [Host.Storage] found.
type StackStorage struct {
	Held []HeldStorage
	// Waiting is the services that are down because the engine found storage
	// missing when it last started them. One that was stopped, or that ended by
	// itself, is not among them.
	Waiting []string
}

// Storage looks, on the engine, for the marker files the stack's containers do
// not start without. It evaluates no recipe and takes no lock. It looks through
// containers that never start, one for each storage, so it takes a fraction of
// a second, and up to 20 for storage that hangs. One that hung is not looked at
// again before what it left can be removed. Which ID a marker holds is checked
// by a start, against the recipe.
//
// A stack without such containers has none: those made by an earlier version,
// of a recipe without `expect`, and of a stack that start refuses.
func (h *Host) Storage(ctx context.Context, stack string) (StackStorage, error) {
	if stack == "" {
		return StackStorage{}, &Error{Reason: ReasonInvalidRequest, Detail: "Stack is required"}
	}
	engine, err := h.connect(ctx)
	if err != nil {
		return StackStorage{}, planError(ctx, err, nil)
	}
	defer engine.Close()
	found, waiting, err := core.ReadHeldStorage(ctx, engine, stack)
	if err != nil {
		return StackStorage{}, planError(ctx, err, nil)
	}
	out := make([]HeldStorage, len(found))
	for i, f := range found {
		slices.Sort(f.Services)
		out[i] = HeldStorage{Services: slices.Compact(f.Services), State: StoragePresent}
		switch f.State {
		case "":
		case orchestrator.StorageMissing:
			out[i].State = StorageMissing
		default:
			out[i].State = StorageUnreadable
		}
	}
	return StackStorage{Held: out, Waiting: waiting}, nil
}
