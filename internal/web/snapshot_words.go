package web

import "cmp"

// snapshotSays is a snapshot's state on its line: the kind of mark and the words.
type snapshotSays struct{ Kind, Words string }

var snapshotWords = map[string]snapshotSays{
	"saving":         {"waiting", "Being saved"},
	"saved":          {"ok", "Saved"},
	"failed":         {"wrong", "Save failed"},
	"unknown":        {"unknown", "Save not known"},
	"expired":        {"off", "Expired"},
	"removing":       {"waiting", "Being deleted"},
	"removed":        {"off", "Deleted"},
	"remove_failed":  {"wrong", "Delete failed"},
	"remove_unknown": {"unknown", "Deletion not known"},
}

// Says puts a snapshot's state in words, with what keeps a saved one from being
// restored. A state without words shows as it was reported, as unknown.
func (r snapshotRow) Says() snapshotSays {
	says, ok := snapshotWords[r.State]
	if !ok {
		return snapshotSays{"unknown", cmp.Or(r.State, "State not reported")}
	}
	if r.State != "saved" && r.State != "expired" {
		return says
	}
	switch {
	case r.Gone:
		return snapshotSays{"wrong", says.Words + ", image gone"}
	case r.Unchecked:
		return snapshotSays{"unknown", says.Words + ", image not checked"}
	case r.Origin == "unreadable":
		return snapshotSays{"unknown", says.Words + ", records not readable"}
	}
	return says
}
