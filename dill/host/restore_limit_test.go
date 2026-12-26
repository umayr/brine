//go:build linux || darwin

package host_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

const restoreLimitRecipe = `amends "../dill.pkl"
config { engine = "docker"; volumes { ["data"] {} }; services {
  ["db"] { image = "postgres:" + read("env:VERSION")
    mounts { new VolumeMount { volume = "data"; target = "/data" } }
    snapshot { image = "tool"; save = List("dump"); restore = List("load"); keep { count = 3 }
      mounts { new VolumeMount { volume = "data"; target = "/data" } } } }
} }
`

// A restore that takes longer than the request's Timeout is not cut short by
// it: it has a limit of its own, which the plan names.
func TestRestoreIsNotBoundByTheDeploymentsTimeout(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, restoreLimitRecipe, nil)
	r.up()
	r.vars["VERSION"] = "2"
	r.up()
	saved, err := r.h.Snapshots(context.Background(), "app")
	if err != nil || len(saved) == 0 {
		t.Fatal(err, saved)
	}
	r.restore = map[string]string{"db": saved[0].ID}
	r.images = map[string]string{"db": saved[0].ImageID}
	r.engine.restores = r.request().Timeout + time.Second
	plan, err := r.plan()
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	named := false
	for _, step := range plan.Snapshots {
		named = named || step.Action == host.SnapshotRestore && strings.Contains(step.Detail, "for 6h,")
	}
	if !named {
		t.Fatalf("the plan does not say how long the restore may run: %+v", plan.Snapshots)
	}
	res, err := r.apply(plan, 0, "")
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, detailOf(err), res)
	}
}
