package host_test

import (
	"context"
	"testing"

	"github.com/umayr/brine/dill/host"
)

const shipJobRecipe = `amends "../dill.pkl"
config { engine = "docker"
  jobs {
    ["seed"] { image = "busybox"; command = List("true")
      mounts { new BindMount { source = "./seed"; target = "/seed" } } }
    ["first"] { image = "busybox"; command = List("true")
      mounts { new BindMount { source = "./first"; target = "/first" } } }
    ["then"] { image = "busybox"; command = List("true"); afterJobs { "first" } }
    ["report"] { image = "busybox"; command = List("true"); trigger = "manual"
      mounts { new BindMount { source = "./report"; target = "/report" } } }
  }
  services {
    ["web"] { image = "busybox"; hooks = new { beforeUp { new { job = "then" } } } }
    ["db"] { image = "busybox"; hooks = new { beforeDown { new { job = "seed" } } } }
  }
}
`

// A whole-stack Up ships the binds of every job; one with Services those of the
// jobs their hooks reach. A job's file never restarts anything.
func TestShipBindsOfJobs(t *testing.T) {
	r := newShipRig(t, map[string]string{"app/seed/a": "A", "app/first/b": "B", "app/report/c": "C"})
	r.write(r.root, "app/main.pkl", shipJobRecipe)
	for name, tc := range map[string]struct {
		services []string
		want     map[string]host.Verb
	}{
		"stack": {nil, map[string]host.Verb{"file:app/seed/a": host.VerbCreate, "file:app/first/b": host.VerbCreate, "file:app/report/c": host.VerbCreate}},
		"web":   {[]string{"web"}, map[string]host.Verb{"file:app/first/b": host.VerbCreate}},
		"db":    {[]string{"db"}, map[string]host.Verb{"file:app/seed/a": host.VerbCreate}},
	} {
		request := r.request()
		request.Services = tc.services
		changes, _, err := r.h.Ship(context.Background(), request, false)
		if err != nil {
			t.Fatal(name, err)
		}
		wantVerbs(t, changes, tc.want)
	}
	if _, _, err := r.ship(true); err != nil {
		t.Fatal(err)
	}
	r.write(r.root, "app/first/b", "B2")
	changes, restart, err := r.ship(false)
	if err != nil || len(restart) != 0 || verbs(changes)["file:app/first/b"] != host.VerbUpdate {
		t.Fatal(changes, restart, err)
	}
}
