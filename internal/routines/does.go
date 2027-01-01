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
	// reviewed, and waits for how it ends. sent is called with the item before
	// anything of a request ID that is not yet written down is sent, and a false
	// answer means that nothing may be. An item is Running when ctx ends first.
	Apply(ctx context.Context, who Person, m Target, it Item, before Before, sent func(Item) bool) Item
	// Maintain sends the ordinary stop of a stack for Stop all, or for Bring
	// back the start of what that stopped, and waits for how it ends. Nothing
	// was reviewed but the stacks. It calls sent as Apply does. An item of a
	// stop ends Refused where it is known that nothing was stopped, and one of a
	// start Skipped where there is nothing left to start.
	Maintain(ctx context.Context, who Person, host string, m Target, it Item, sent func(Item) bool) Item
	// Schedule queues one item as a schedule of its stack would and waits for
	// it, and calls sent as Apply does.
	Schedule(ctx context.Context, r Routine, m Target, it Item, before Before, sent func(Item) bool) Item
	// Withdraw takes an item's request off the queue, where nothing has begun on
	// it. It is NotRun then.
	Withdraw(it Item)
	// Outcome reads what became of an item's request since it was last seen. It
	// is NotRun where nothing of it was sent.
	Outcome(ctx context.Context, it Item) Item
	// Await waits for the end of an item's request, which may be running. The
	// item stays Running when ctx ends first.
	Await(ctx context.Context, it Item) Item
	// Resume is a context that acts as who does now, or false where they may no
	// longer run routines or that cannot be told.
	Resume(ctx context.Context, who Person) (context.Context, bool)
	// Asked says that a run of the routine asks. It is said again after a
	// restart.
	Asked(ctx context.Context, r Routine, run Run)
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
	// Resumed says that the run goes on after Brine restarted.
	Resumed bool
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
