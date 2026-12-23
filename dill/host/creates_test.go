//go:build linux || darwin

package host_test

import (
	"testing"

	"github.com/umayr/brine/dill/host"
)

const createsRecipe = `amends "../dill.pkl"
config { engine = "docker"; volumes { ["data"] {} }; services {
  ["db"] { image = "postgres:" + read("env:VERSION")
    mounts { new VolumeMount { volume = "data"; target = "/data" } } }
  ["web"] { image = "busybox"; mounts { new VolumeMount { volume = "data"; target = "/shared" } } }
} }
`

// A first plan lists the network and the named volumes that are created with
// the containers, each once. Once they exist they are not listed, and a plan
// with nothing else to do has nothing to change.
func TestPlanListsTheVolumesAndNetworkItCreates(t *testing.T) {
	r := newUpRig(t, createsRecipe, nil)
	created := func(plan host.Plan) map[string]int {
		out := map[string]int{}
		for _, c := range plan.Changes {
			if c.Verb == host.VerbCreate && (c.Resource.Kind == host.Volume || c.Resource.Kind == host.Network) {
				out[string(c.Resource.Kind)+" "+c.Resource.Name]++
			}
		}
		return out
	}
	plan, err := r.plan()
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	got := created(plan)
	if len(got) != 2 || got["network app"] != 1 || got["volume app_data"] != 1 {
		t.Fatalf("a first plan creates %v", got)
	}
	res := r.up()
	for _, item := range res.Resources {
		if (item.Resource.Kind == host.Volume || item.Resource.Kind == host.Network) && item.State != host.ResourceDone {
			t.Errorf("%s %s is %s", item.Resource.Kind, item.Resource.Name, item.State)
		}
	}
	if plan, err = r.plan(); err != nil {
		t.Fatal(err, detailOf(err))
	}
	for _, c := range plan.Changes {
		if c.Verb != host.VerbNone {
			t.Fatalf("nothing changed, and the plan has %s %s %s", c.Verb, c.Resource.Kind, c.Resource.Name)
		}
	}
	// A container that is replaced creates nothing that is there already.
	r.vars["VERSION"] = "2"
	if plan, err = r.plan(); err != nil || planned(plan, "db") != host.VerbRecreate || len(created(plan)) != 0 {
		t.Fatal(err, created(plan), plan.Changes)
	}
}

const hashRecipe = `amends "../dill.pkl"
config { engine = "docker"; services {
  ["db"] { image = "postgres:" + read("env:VERSION") }
  ["web"] { image = "busybox"; hostname = if (read("env:VERSION") == "1") "first" else null }
} }
`

// A plan shows people the hashes only in words, and only for a container that
// has no other difference to show. Both are still recreated.
func TestPlanShowsTheHashOnlyAsTheOnlyReason(t *testing.T) {
	r := newUpRig(t, hashRecipe, nil)
	r.up()
	r.vars["VERSION"] = "2"
	plan, err := r.plan()
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	fields := map[string][]string{}
	for _, c := range plan.Changes {
		if c.Resource.Kind == host.Container {
			for _, f := range c.Fields {
				fields[c.Resource.Service] = append(fields[c.Resource.Service], f.Name)
			}
		}
	}
	if planned(plan, "db") != host.VerbRecreate || planned(plan, "web") != host.VerbRecreate {
		t.Fatal(plan.Changes)
	}
	if got := fields["db"]; len(got) != 1 || got[0] != "image" {
		t.Fatalf("db shows %v", got)
	}
	if got := fields["web"]; len(got) != 1 || got[0] != "configuration" {
		t.Fatalf("web shows %v", got)
	}
}
