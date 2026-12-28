package web

import (
	"testing"

	dill "github.com/umayr/brine/dill/host"
)

func TestSnapshotStateOnItsLine(t *testing.T) {
	// Every state Dill lists has a mark of its own.
	for _, state := range []dill.SnapshotState{dill.SnapshotSaving, dill.SnapshotSaved, dill.SnapshotFailed, dill.SnapshotUnknown,
		dill.SnapshotExpired, dill.SnapshotRemoving, dill.SnapshotRemoved, dill.SnapshotRemoveFailed, dill.SnapshotRemoveUnknown} {
		if snapshotMarks[string(state)] == "" {
			t.Errorf("%s has no mark", state)
		}
	}
	for _, c := range []struct {
		row  snapshotRow
		want snapshotSays
	}{
		{snapshotRow{State: "saved"}, snapshotSays{"ok", "", "Saved"}},
		{snapshotRow{State: "saved", Gone: true}, snapshotSays{"wrong", "Cannot be restored", "Saved"}},
		{snapshotRow{State: "expired", Unchecked: true}, snapshotSays{"unknown", "Cannot be restored", "Expired"}},
		{snapshotRow{State: "saved", Origin: "unreadable"}, snapshotSays{"unknown", "Cannot be restored", "Saved"}},
		{snapshotRow{State: "removed", Origin: "unreadable"}, snapshotSays{"off", "", "Removed"}},
		{snapshotRow{State: "remove_unknown"}, snapshotSays{"unknown", "", "Removal unknown"}},
		{snapshotRow{State: "something_new"}, snapshotSays{"unknown", "", "Something_new"}},
		{snapshotRow{}, snapshotSays{"unknown", "", "Unknown"}},
	} {
		if got := c.row.Says(); got != c.want {
			t.Errorf("%+v: got %+v, want %+v", c.row, got, c.want)
		}
	}
}
