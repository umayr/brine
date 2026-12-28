package web

import (
	"testing"

	dill "github.com/umayr/brine/dill/host"
)

func TestSnapshotStateInWords(t *testing.T) {
	// Every state Dill reports has words of its own.
	for _, state := range []dill.SnapshotState{dill.SnapshotSaving, dill.SnapshotSaved, dill.SnapshotFailed, dill.SnapshotUnknown,
		dill.SnapshotExpired, dill.SnapshotRemoving, dill.SnapshotRemoved, dill.SnapshotRemoveFailed, dill.SnapshotRemoveUnknown} {
		if _, ok := snapshotWords[string(state)]; !ok {
			t.Errorf("%s has no words", state)
		}
	}
	for _, c := range []struct {
		row  snapshotRow
		want snapshotSays
	}{
		{snapshotRow{State: "saved"}, snapshotSays{"ok", "Saved"}},
		{snapshotRow{State: "saved", Gone: true}, snapshotSays{"wrong", "Saved, image gone"}},
		{snapshotRow{State: "expired", Unchecked: true}, snapshotSays{"unknown", "Expired, image not checked"}},
		{snapshotRow{State: "saved", Origin: "unreadable"}, snapshotSays{"unknown", "Saved, records not readable"}},
		{snapshotRow{State: "removed", Origin: "unreadable"}, snapshotSays{"off", "Deleted"}},
		{snapshotRow{State: "something_new"}, snapshotSays{"unknown", "something_new"}},
		{snapshotRow{}, snapshotSays{"unknown", "State not reported"}},
	} {
		if got := c.row.Says(); got != c.want {
			t.Errorf("%+v: got %+v, want %+v", c.row, got, c.want)
		}
	}
}
