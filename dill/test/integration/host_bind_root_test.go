//go:build integration

package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// A stack the dill command deployed plans as unchanged through the host when
// BindRoot names the folder it was deployed from, though the recipe is a copy
// made for the request. Without BindRoot, its relative binds would resolve
// against the copy, and the plan is refused before data is left behind.
func TestHostBindRootMatchesCommand(t *testing.T) {
	f := newApplyFixture(t)
	write := func(root, name, body string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A nested entrypoint, with ./ and ../ sources, as the command resolves them.
	recipe := `amends "../dill.pkl"
config { engine = "` + f.env + `"; services {
["web"] { image = "` + applyImage + `"; pullPolicy = "missing"; command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
  mounts { new BindMount { source = "./data"; target = "/data" } new BindMount { source = "../shared"; target = "/shared"; readOnly = true } } }
} }
`
	write(f.root, "app/main.pkl", recipe)
	write(f.root, "app/data/written", "data the service wrote")
	write(f.root, "shared/settings", "shared")
	cmd := exec.Command(f.bin, "--engine", f.env, "-f", filepath.Join(f.root, "app", "main.pkl"), "-p", f.stack, "--timeout", "2m", "up")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("dill up: %v\n%s", err, out)
	}

	// The copy for one request has the project's files and empty folders.
	copied, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join(f.root, "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	write(copied, "dill.pkl", string(schema))
	write(copied, "app/main.pkl", recipe)
	for _, dir := range []string{"app/data", "shared"} {
		if err := os.MkdirAll(filepath.Join(copied, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	request := func(bindRoot string) host.Request {
		return host.Request{Action: host.Up, Stack: f.stack, Recipe: &host.Recipe{Root: copied, Entrypoint: "app/main.pkl", BindRoot: bindRoot}}
	}

	_, err = f.h.Plan(f.ctx, request(""))
	if reasonOf(t, err) != host.ReasonDataLeftBehind {
		t.Fatal("a plan against the copy was not refused:", err)
	}
	detail := failureDetail(err)
	for _, want := range []string{filepath.Join(f.root, "app", "data"), filepath.Join(copied, "app", "data"), "move the data first"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("refusal %q does not say %q", detail, want)
		}
	}

	p := f.plan(request(f.root))
	containers := 0
	for _, change := range p.Changes {
		if change.Resource.Kind != host.Container {
			continue
		}
		containers++
		if change.Verb != host.VerbNone {
			t.Fatalf("%s: %s, want none", change.Resource.Name, change.Verb)
		}
	}
	if containers != 1 {
		t.Fatalf("%d containers in the plan, want 1: %+v", containers, p.Changes)
	}
}
