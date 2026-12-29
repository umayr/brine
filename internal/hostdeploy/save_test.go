package hostdeploy

import (
	"strconv"
	"testing"
)

// Retention keeps what a save goes by, so that pruning never has it take an
// earlier deploy, or miss a recover.
func TestRetentionKeepsWhatASaveGoesBy(t *testing.T) {
	t.Parallel()
	var all []*Record // newest first
	add := func(id string, action Action, outcome Outcome) {
		all = append(all, &Record{RequestID: id, Host: "h1", Action: action, State: StateRecorded, Outcome: outcome})
	}
	for i := range keptRecords {
		add("job"+strconv.Itoa(i), ActionJob, OutcomeSucceeded)
	}
	add("down", ActionDown, OutcomeSucceeded)
	add("declined", ActionUp, OutcomeDeclined)
	add("failed", ActionUp, OutcomeFailed)
	add("recover", ActionRecover, OutcomeFailed)
	add("deployed", ActionUp, OutcomeSucceeded)
	kept := needed(all, Noted{})
	for _, id := range []string{"failed", "recover"} {
		if !kept[id] {
			t.Error("pruned", id)
		}
	}
}
