//go:build integration

package integration

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	importer "github.com/umayr/brine/dill/internal/import"
)

func TestCompletionDependencyOnRealEngine(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-dep-%d", time.Now().UnixNano())
	cfg := filepath.Join(t.TempDir(), "compose.pkl")
	// Keep the importer offline. Supply engine selection and fixture commands in
	// a local amendment instead of teaching the importer unrelated Compose fields.
	converted, err := importer.ConvertWithOptions(strings.NewReader(`services:
  migration: {image: docker.io/library/busybox:1.36}
  app:
    image: docker.io/library/busybox:1.36
    depends_on: {migration: {condition: service_completed_successfully}}
`), filepath.Join(root, "dill.pkl"), importer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(cfg), "imported.pkl"), converted, 0600); err != nil {
		t.Fatal(err)
	}
	write := func(exit int) {
		t.Helper()
		s := fmt.Sprintf(`amends "imported.pkl"
name = %q
 engine = %q
 services {
 ["migration"] { restart = "no"; command = new Listing { "sh"; "-c"; "exit %d" } }
 ["app"] { stopGracePeriod = 1.s; command = new Listing { "sleep"; "300" } }
 }`, stack, env.engine, exit)
		if err := os.WriteFile(cfg, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(7)
	cleanupStack(t, bin, cfg, stack)
	args := []string{"-f", cfg, "--timeout", testTimeout(), "up"}
	out, err := exec.Command(bin, args...).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "status 7") {
		t.Fatalf("did not observe failed dependency: %s %v", out, err)
	}
	if _, err := runEngineRaw(t, env.engine, "inspect", stack+"_app"); err == nil {
		t.Fatal("launched blocked app")
	}
	start := func() string {
		return runEngine(t, env.engine, "inspect", "--format", "{{.State.StartedAt}}", stack+"_migration")
	}
	// The same recipe runs the failed one again.
	before := start()
	if out, err := exec.Command(bin, args...).CombinedOutput(); err == nil || !strings.Contains(string(out), "status 7") || start() == before {
		t.Fatalf("failed dependency not run again: %s %v", out, err)
	}
	write(0)
	runDill(t, true, bin, args...)
	if containerState(t, env.engine, stack+"_app") != "running" {
		t.Fatal("app not started")
	}
	before = start()
	runDill(t, true, bin, args...)
	if start() != before {
		t.Fatal("replayed completed dependency")
	}
	// Request the prerequisite first: the dependent must still be removed first.
	removed := runDill(t, true, bin, "-f", cfg, "down", "migration", "app")
	rows := strings.Fields(removed)
	if len(rows) != 4 || rows[0] != "removing" || rows[1] != "app" || rows[2] != "removing" || rows[3] != "migration" {
		t.Fatalf("unexpected removal order: %q", removed)
	}
	for _, name := range []string{"app", "migration"} {
		if _, err := runEngineRaw(t, env.engine, "inspect", stack+"_"+name); err == nil {
			t.Fatalf("%s still exists", name)
		}
	}
}
