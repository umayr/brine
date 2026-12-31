//go:build linux || darwin

package host_test

import (
	"slices"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// A service that restarts for bound files is told which of them, at most three
// by name.
func TestRestartNamesTheBoundFilesThatChange(t *testing.T) {
	t.Parallel()
	// conf/a is bound twice, and named once.
	r := newUpRig(t, `amends "../dill.pkl"
engine = "docker"; services {
["web"] { image = "busybox"
  restart = "no"
  mounts { ["/etc/conf"] { bind = "./conf" }; ["/etc/a"] { bind = "./conf/a" } } }
}
`, map[string]string{"app/conf/a": "one", "app/conf/b": "one", "app/conf/c": "one", "app/conf/d": "one", "app/conf/e": "one"})
	r.up()
	changed := []string{"a", "b", "c", "d", "e"}
	for _, step := range []struct {
		files int
		want  string
	}{
		{1, "app/conf/a"},
		{2, "app/conf/a, app/conf/b"},
		{3, "app/conf/a, app/conf/b, app/conf/c"},
		{5, "app/conf/a, app/conf/b, app/conf/c and 2 more"},
	} {
		for _, name := range changed[:step.files] {
			r.write("app/conf/"+name, "two")
		}
		for _, rollback := range []bool{false, true} {
			r.rollback = rollback
			plan, err := r.plan()
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(plan.Changes, func(c host.Change) bool { return c.Resource.Kind == host.Container })
			if i < 0 || plan.Changes[i].Detail != step.want {
				t.Fatalf("%d files, rollback %v: %+v", step.files, rollback, plan.Changes)
			}
		}
	}
}
