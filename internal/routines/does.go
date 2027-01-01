package routines

import (
	"context"
	"slices"
)

// Does makes each item of a run the ordinary request of its stack.
type Does interface {
	// Plan plans one item of a run started by hand and sends nothing. The item
	// comes back Planned, UpToDate, Skipped or Refused.
	Plan(ctx context.Context, who Person, m Target, it Item, before Before) Item
	// Discard forgets the review of a planned item that will not be sent.
	Discard(it Item)
	// Apply sends a planned item if what it would do is still what was
	// reviewed, and waits for how it ends. sent is called with the request's ID
	// once it has one, before the wait where it can be. Where it is called
	// before anything is sent, a false answer means that nothing may be.
	Apply(ctx context.Context, who Person, m Target, it Item, before Before, sent func(id string) bool) Item
	// Schedule queues one item as a schedule of its stack would and waits for
	// it. It returns a Running item when ctx ends first.
	Schedule(ctx context.Context, r Routine, m Target, it Item, before Before, sent func(id string) bool) Item
	// Outcome reads what became of an item's request since it was last seen.
	Outcome(ctx context.Context, it Item) Item
	// CanSchedule reports whether Brine runs schedules.
	CanSchedule() bool
	// Missed says that a scheduled time of the routine passed without a run.
	Missed(ctx context.Context, r Routine, reason string)
}

// Before is what the items ahead of one have to do with its stack.
type Before struct {
	// Reviewed says that an earlier item of the run has a saved plan of the
	// stack, which a new plan has to leave.
	Reviewed bool
	// Deploys says that an earlier item of the run deploys or updates the stack.
	Deploys bool
	// Touched says that the run sent something for the stack, so that a plan
	// reviewed before that may be of other containers than are there now.
	Touched bool
	// Stopped says that the routine stopped the stack, or is planned to, so that
	// an update does not leave it for being stopped, and brings it up.
	Stopped bool
}

// before is what is ahead of items[i]. past are the items of the runs that this
// run continues, oldest first. A stop has Changes where it had something to
// stop. While a run is planned, what is planned ahead counts as done.
func before(past, items []Item, i int) (b Before) {
	id := items[i].ID
	note := func(it Item) {
		if it.ID != id || it.State != Succeeded && it.State != Planned {
			return
		}
		switch it.Action {
		case Stop:
			b.Stopped = b.Stopped || len(it.Changes) > 0
		case Start, Deploy, Update, Restart:
			b.Stopped = false
		}
	}
	for _, it := range past {
		note(it)
	}
	for _, it := range items[:i] {
		note(it)
		if it.ID != id {
			continue
		}
		b.Reviewed = b.Reviewed || it.RequestID != ""
		b.Deploys = b.Deploys || it.Action == Deploy || it.Action == Update
		b.Touched = b.Touched || slices.Contains([]State{Succeeded, Failed, Unknown, Running}, it.State)
	}
	return b
}
