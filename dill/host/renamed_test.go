//go:build linux || darwin

package host_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

func renameRecipe(service string) string {
	return `amends "../dill.pkl"
config { engine = "docker"
  volumes { ["data"] {} }
  services { ["` + service + `"] { image = "postgres"
    mounts { new VolumeMount { volume = "data";target = "/var/lib/data" } } } }
}
`
}

func keptChange(t *testing.T, plan host.Plan) host.Change {
	t.Helper()
	i := slices.IndexFunc(plan.Changes, func(c host.Change) bool { return c.Verb == host.VerbKeep && c.Resource.Kind == host.Container })
	if i < 0 {
		t.Fatal(plan.Changes)
	}
	return plan.Changes[i]
}

// A renamed service leaves its old container running on the same volume. The
// review says so, by name, and removes it only when that is chosen.
func TestRenamedServiceIsNamedAndRemovedOnlyWhenChosen(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, renameRecipe("db"), nil)
	r.up()
	r.write("app/main.pkl", renameRecipe("postgres"))
	plan, err := r.plan()
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	old := keptChange(t, plan)
	if old.Resource.Service != "db" || !slices.Equal(old.Services, []string{"postgres"}) ||
		!strings.Contains(old.Detail, "still running") || !strings.Contains(old.Detail, "shares app_data with postgres") {
		t.Fatalf("%+v", old)
	}
	// Not chosen: the old one stays, and the record says why it is there.
	res, err := r.apply(plan, 0, "")
	if err != nil || r.container("db").status != "running" {
		t.Fatal(res, err)
	}
	i := slices.IndexFunc(res.Resources, func(x host.ResourceResult) bool { return x.State == host.ResourceKept })
	if i < 0 || !strings.Contains(res.Resources[i].Detail, "no longer has service db") {
		t.Fatalf("%+v", res.Resources)
	}
	// The choice is bound by the digest.
	r.prune = true
	chosen, err := r.plan()
	if err != nil || chosen.Digest == plan.Digest || planned(chosen, "db") != host.VerbRemove {
		t.Fatal(err, chosen.Changes)
	}
	r.prune = false
	without, err := r.plan()
	if err != nil {
		t.Fatal(err)
	}
	r.prune = true
	if res, err := r.apply(without, 0, ""); err == nil || res.Reason != host.ReasonReviewChanged {
		t.Fatal(res, err)
	}
	r.up()
	if r.container("db").id != "" || r.container("postgres").status != "running" {
		t.Fatal("the old container is still there")
	}
	if len(r.engine.base.volumes) == 0 || r.engine.base.volumes["app_data"] == nil {
		t.Fatal("the volume is gone", r.engine.base.deleted)
	}
}
