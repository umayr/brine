package web

import (
	"cmp"
	"strings"

	"github.com/umayr/brine/internal/deploys"
)

// snapshotSays is a snapshot's state on its line: the kind of mark, what the
// mark is called when the data cannot be restored, and the words.
type snapshotSays struct{ Kind, Label, Words string }

// snapshotMarks are the marks of the states a snapshot is listed with. One that
// is not here is never shown as fine.
var snapshotMarks = map[string]string{
	"saving": "running", "saved": "ok", "failed": "wrong", "unknown": "unknown", "expired": "off",
	"removing": "running", "removed": "off", "remove_failed": "wrong", "remove_unknown": "unknown",
}

// Says is the state in the words it is listed with, and its mark. A saved one
// that cannot be restored has that on its mark; its line opens to why.
func (r snapshotRow) Says() snapshotSays {
	words := strings.Replace(cmp.Or(r.State, deploys.ClassWord("unknown")), "remove_", "removal ", 1)
	says := snapshotSays{Kind: cmp.Or(snapshotMarks[r.State], "unknown"), Words: capitalize(words)}
	if r.State != "saved" && r.State != "expired" {
		return says
	}
	switch {
	case r.Gone:
		says.Kind, says.Label = "wrong", "Cannot be restored"
	case r.Unchecked || r.Origin == "unreadable":
		says.Kind, says.Label = "unknown", "Cannot be restored"
	}
	return says
}
