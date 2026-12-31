package host_test

import (
	"context"
	"maps"
	"testing"

	"github.com/umayr/brine/dill/host"
)

const draftBefore = `amends "../dill.pkl"
engine = "docker"; services {
["same"] { image = "busybox"; restart = "no" }
["edited"] { image = "busybox:1"; restart = "no" }
["gone"] { image = "busybox"; restart = "no" }
}
`

const draftAfter = `amends "../dill.pkl"
engine = "docker"; services {
["same"] { image = "busybox"; restart = "no" }
["edited"] { image = "busybox:2"; restart = "no" }
["added"] { image = "busybox"; restart = "no" }
}
`

// A draft of a stack that runs says of each service what an up would do with it.
func TestADraftTellsNewChangedRemovedAndUnchangedServices(t *testing.T) {
	r := newUpRig(t, draftBefore, nil)
	r.timeout = unhurried
	r.up()
	r.write("app/main.pkl", draftAfter)
	request := r.request()
	request.Draft, request.Timeout = true, 0
	plan, err := r.h.Plan(context.Background(), request)
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	verbs := map[string]host.Verb{}
	for _, c := range plan.Changes {
		if c.Resource.Kind == host.Container {
			verbs[c.Resource.Service] = c.Verb
		}
	}
	// A service that left the recipe keeps its container.
	if want := map[string]host.Verb{"same": host.VerbNone, "edited": host.VerbRecreate, "added": host.VerbCreate, "gone": host.VerbKeep}; !maps.Equal(verbs, want) {
		t.Errorf("verbs %v, want %v", verbs, want)
	}
	if plan.Digest != "" {
		t.Error("a draft's plan can be applied")
	}
}
