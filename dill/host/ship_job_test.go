package host_test

import (
	"context"
	"strings"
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
	t.Parallel()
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

// A job run says which folders it binds, so that a caller can tell whether the
// engine sees them. A missing one does not fail: it declines nothing.
func TestJobPlanChecksItsBinds(t *testing.T) {
	t.Parallel()
	r := newShipRig(t, map[string]string{"app/report/c": "C"})
	r.write(r.root, "app/main.pkl", shipJobRecipe)
	request := r.request()
	request.Action, request.JobName = host.Job, "report"
	request.Recipe.ShipBinds = false
	plan, err := r.h.Plan(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Checks) != 1 || plan.Checks[0].ID != host.CheckBindSource || plan.Checks[0].Status == host.CheckFail ||
		!strings.HasSuffix(plan.Checks[0].Resource.Name, "/app/report") {
		t.Fatalf("checks: %+v", plan.Checks)
	}
}
