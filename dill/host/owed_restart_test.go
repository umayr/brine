//go:build linux || darwin

package host_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

const owedRecipe = `amends "../dill.pkl"
config { engine = "docker"; services {
  ["web"] { image = "busybox"
    mounts { new BindMount { source = "./app.conf"; target = "/etc/app.conf" } } }
} }
`

func planned(plan host.Plan, service string) host.Verb {
	i := slices.IndexFunc(plan.Changes, func(c host.Change) bool { return c.Resource.Kind == host.Container && c.Resource.Service == service })
	if i < 0 {
		return ""
	}
	return plan.Changes[i].Verb
}

// A file that was delivered and not yet read owes its service a restart, also
// when the run that delivered it ended before the restart.
func TestRestartOwedAfterAnEarlierRunDeliveredTheFile(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, owedRecipe, map[string]string{"app/app.conf": "one"})
	r.up()
	r.write("app/app.conf", "two")
	r.engine.refuse = func(method, path string) bool { return method == http.MethodPost && strings.HasSuffix(path, "/stop") }
	plan, err := r.plan()
	if err != nil || planned(plan, "web") != host.VerbRestart {
		t.Fatal(err, plan.Changes)
	}
	if res, err := r.apply(plan, 0, ""); err == nil || res.Outcome == host.OutcomeSucceeded {
		t.Fatal(res)
	}
	r.engine.refuse = nil
	if got := r.container("web"); got.read != "one" {
		t.Fatalf("%+v", got)
	}

	plan, err = r.plan()
	if err != nil || planned(plan, "web") != host.VerbRestart {
		t.Fatal("the restart is no longer owed: ", err, plan.Changes)
	}
	r.up()
	if got := r.container("web"); got.read != "two" {
		t.Fatalf("%+v", got)
	}
	// Once the container has started again, nothing is owed.
	if plan, err = r.plan(); err != nil || planned(plan, "web") != host.VerbNone {
		t.Fatal(err, plan.Changes)
	}
}
