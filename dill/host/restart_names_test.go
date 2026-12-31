//go:build linux || darwin

package host_test

import (
	"slices"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// A service that restarts for bound files is told which of them, by name.
func TestRestartNamesTheBoundFilesThatChange(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, `amends "../dill.pkl"
engine = "docker"; services {
["web"] { image = "busybox"
  restart = "no"
  mounts { ["/etc/app.conf"] { bind = "./app.conf" }; ["/etc/b.conf"] { bind = "./b.conf" } } }
}
`, map[string]string{"app/app.conf": "one", "app/b.conf": "one"})
	r.up()
	r.write("app/app.conf", "two")
	r.write("app/b.conf", "two")
	for _, rollback := range []bool{false, true} {
		r.rollback = rollback
		plan, err := r.plan()
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(plan.Changes, func(c host.Change) bool { return c.Resource.Kind == host.Container })
		if i < 0 || plan.Changes[i].Detail != "app/app.conf\napp/b.conf" {
			t.Fatalf("rollback %v: %+v", rollback, plan.Changes)
		}
	}
}
