package hostdeploy

import (
	"testing"

	"github.com/umayr/brine/internal/agentapi"
)

// Only a tag that an update of Brine's moved, under a container that still runs
// what was deployed, is not a change made outside Brine.
func TestMovedByUpdate(t *testing.T) {
	const old, pulled, other = "sha256:aaaaaaaaaaaa1111", "sha256:bbbbbbbbbbbb2222", "cccccccccccc"
	record := func(action, image string) *Record {
		return &Record{Action: action, Result: []byte(`{"resources":[{"resource":{"kind":"container","service":"web"},"imageId":"` + image + `"}]}`)}
	}
	change := func(before, after string, more ...string) *agentapi.PlannedChange {
		c := &agentapi.PlannedChange{Verb: "recreate", Resource: &agentapi.DeployResource{Kind: "container", Service: "web"},
			Fields: []*agentapi.PlannedField{{Name: "image_id", Before: before, After: after}}}
		for _, name := range more {
			c.Fields = append(c.Fields, &agentapi.PlannedField{Name: name})
		}
		return c
	}
	last := record(ActionUp, old)
	update := []*Record{record(ActionUpdate, pulled)}
	for name, tc := range map[string]struct {
		later  []*Record
		change *agentapi.PlannedChange
		moved  bool
	}{
		"the update's image":             {update, change("aaaaaaaaaaaa", "bbbbbbbbbbbb"), true},
		"no update":                      {nil, change("aaaaaaaaaaaa", "bbbbbbbbbbbb"), false},
		"another image under the tag":    {update, change("aaaaaaaaaaaa", other), false},
		"another image in the container": {update, change(other, "bbbbbbbbbbbb"), false},
		"something else changed too":     {update, change("aaaaaaaaaaaa", "bbbbbbbbbbbb", "env"), false},
		"pulled by no update":            {[]*Record{record(ActionUp, pulled)}, change("aaaaaaaaaaaa", "bbbbbbbbbbbb"), false},
	} {
		if moved, _ := MovedByUpdate(last, tc.later, tc.change); moved != tc.moved {
			t.Errorf("%s: moved=%t", name, moved)
		}
	}
}
