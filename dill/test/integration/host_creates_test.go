//go:build integration

package integration

import (
	"testing"

	"github.com/umayr/brine/dill/host"
)

// A first plan lists the stack's network and the plain volume that are created
// with the container, and the plan after the deploy lists nothing to change.
func TestHostPlanListsWhatItCreates(t *testing.T) {
	f := newApplyFixture(t)
	f.recipeWith(`volumes { ["data"] {} }`, map[string]string{"web": sleeper(`mounts { new VolumeMount { volume = "data"; target = "/data" } }`)})
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "x"}
	t.Cleanup(func() { runEngineRaw(t, f.env, "volume", "rm", f.stack+"_data") })
	first := f.plan(r)
	created := map[string]bool{}
	for _, c := range first.Changes {
		if c.Verb == host.VerbCreate && c.Resource.Kind != host.Container {
			created[string(c.Resource.Kind)+" "+c.Resource.Name] = true
		}
	}
	if len(created) != 2 || !created["network "+f.stack] || !created["volume "+f.stack+"_data"] {
		t.Fatalf("a first plan creates %v", created)
	}
	res, err := f.apply(r, first)
	if err != nil {
		t.Fatal(err, failureDetail(err), res)
	}
	for _, item := range res.Resources {
		if item.State != host.ResourceDone {
			t.Errorf("%s %s is %s", item.Resource.Kind, item.Resource.Name, item.State)
		}
	}
	runEngine(t, f.env, "volume", "inspect", f.stack+"_data")
	runEngine(t, f.env, "network", "inspect", f.stack)
	for _, c := range f.plan(r).Changes {
		if c.Verb != host.VerbNone {
			t.Fatalf("an unchanged stack plans %s %s %s", c.Verb, c.Resource.Kind, c.Resource.Name)
		}
	}
}
