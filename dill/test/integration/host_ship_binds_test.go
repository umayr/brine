//go:build integration

package integration

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// ShipBinds puts a bound file into BindRoot before the container starts, and a
// changed file restarts the service that binds it, shown in Plan as a restart.
func TestHostShipBinds(t *testing.T) {
	f := newApplyFixture(t)
	bindRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.recipe(map[string]string{"web": `image = "` + applyImage + `"; pullPolicy = "missing"; command = List("sh", "-c", "trap 'exit 0' TERM; while true; do cat /etc/app.conf; sleep 1; done")
  mounts { new BindMount { source = "./app.conf"; target = "/etc/app.conf"; readOnly = true } new BindMount { source = "./data"; target = "/data" } }`})
	if err := os.WriteFile(filepath.Join(f.root, "app.conf"), []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := f.request()
	r.Recipe.BindRoot, r.Recipe.ShipBinds = bindRoot, true
	apply := func() host.Result {
		t.Helper()
		reviewed := f.plan(r)
		res, err := f.h.Apply(f.ctx, host.ApplyRequest{RequestID: f.id(), Request: r, Digest: reviewed.Digest}, nil)
		if err != nil || res.Outcome != host.OutcomeSucceeded {
			t.Fatal(err, failureDetail(err), res)
		}
		return res
	}
	apply()
	if b, err := os.ReadFile(filepath.Join(bindRoot, "app.conf")); err != nil || string(b) != "one" {
		t.Fatalf("shipped file %q %v", b, err)
	}
	if fi, err := os.Stat(filepath.Join(bindRoot, "data")); err != nil || !fi.IsDir() {
		t.Fatal("data folder", err)
	}
	// Nothing changed: nothing to do, and nothing restarts.
	for _, c := range f.plan(r).Changes {
		if c.Verb != host.VerbNone {
			t.Fatalf("an unchanged stack plans %s %s", c.Verb, c.Resource.Name)
		}
	}
	// A changed file restarts the service, in the plan and in the apply.
	if err := os.WriteFile(filepath.Join(f.root, "app.conf"), []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	var restart, update bool
	for _, c := range f.plan(r).Changes {
		restart = restart || c.Resource.Kind == host.Container && c.Verb == host.VerbRestart && c.Resource.Service == "web"
		update = update || c.Resource.Kind == host.File && c.Verb == host.VerbUpdate
	}
	if !restart || !update {
		t.Fatalf("plan: restart=%v update=%v %+v", restart, update, f.plan(r).Changes)
	}
	res := apply()
	if got := serviceResult(res, "web"); got == nil || got.Verb != host.VerbRestart || got.State != host.ResourceDone {
		t.Fatalf("web: %+v", got)
	}
	if b, _ := os.ReadFile(filepath.Join(bindRoot, "app.conf")); string(b) != "two" {
		t.Fatalf("updated file %q", b)
	}
	// A file edited on the host is a conflict, and the stack is untouched.
	if err := os.WriteFile(filepath.Join(bindRoot, "app.conf"), []byte("by hand"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "app.conf"), []byte("three"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.Plan(f.ctx, r); reasonOf(t, err) != host.ReasonBindConflict {
		t.Fatal("conflict:", err)
	}
}
