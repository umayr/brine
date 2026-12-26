package hostdeploy

import (
	"testing"

	"github.com/umayr/brine/internal/agentapi"
)

// A tag that moved, by an update of Brine's or on the host, under a container
// that still runs what was deployed, is not a change made outside Brine.
func TestTagMoved(t *testing.T) {
	t.Parallel()
	const old, pulled, other = "sha256:aaaaaaaaaaaa1111", "sha256:bbbbbbbbbbbb2222", "cccccccccccc"
	record := func(action Action, image string) *Record {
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
		"pulled on the host":             {nil, change("aaaaaaaaaaaa", "bbbbbbbbbbbb"), true},
		"another image under the tag":    {update, change("aaaaaaaaaaaa", other), true},
		"another image in the container": {update, change(other, "bbbbbbbbbbbb"), false},
		"something else changed too":     {update, change("aaaaaaaaaaaa", "bbbbbbbbbbbb", "env"), false},
		"a tag no plan named":            {nil, change("aaaaaaaaaaaa", ""), false},
	} {
		if moved, _ := TagMoved(last, tc.later, tc.change); moved != tc.moved {
			t.Errorf("%s: moved=%t", name, moved)
		}
	}
}
