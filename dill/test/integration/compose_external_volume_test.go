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

func TestImportedExternalVolumeRealEngine(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-ext-%s-%d", env.engine, time.Now().UnixNano())
	logical, external := "dataset", stack+"-fixture"
	dir := t.TempDir()
	cfg := filepath.Join(dir, "compose.pkl")
	converted, err := importer.ConvertWithOptions(strings.NewReader(fmt.Sprintf(`services:
  app:
    image: docker.io/library/busybox:1.36
    command: ["sh", "-c", "while true; do sleep 3600; done"]
    volumes:
      - %s:/data
volumes:
  %s:
    external: true
    name: %s
`, logical, logical, external)), filepath.Join(root, "dill.pkl"), importer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "imported.pkl"), converted, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte(fmt.Sprintf("amends \"imported.pkl\"\nconfig { name = %q; engine = %q }\n", stack, env.engine)), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		out, err := exec.Command(bin, append([]string{"-f", cfg}, args...)...).CombinedOutput()
		return string(out), err
	}
	if volumeExists(t, env.engine, external) {
		t.Fatalf("fixture volume %q unexpectedly exists", external)
	}
	if out, err := run("up"); err == nil || !strings.Contains(out, "missing") {
		t.Fatalf("up without external volume was not rejected: %v %s", err, out)
	}
	if _, err := runEngineRaw(t, env.engine, "inspect", stack+"_app"); err == nil {
		t.Fatal("missing-volume preflight created the app container")
	}
	if _, err := runEngineRaw(t, env.engine, "network", "inspect", stack); err == nil {
		t.Fatal("missing-volume preflight created the stack network")
	}
	runEngine(t, env.engine, "volume", "create", external)
	t.Cleanup(func() {
		if volumeExists(t, env.engine, external) {
			runEngine(t, env.engine, "volume", "rm", external)
		}
	})
	cleanupStack(t, bin, cfg, stack)
	runEngine(t, env.engine, "run", "--rm", "-v", external+":/data", "docker.io/library/busybox:1.36", "sh", "-c", "echo seeded-marker >/data/marker")
	out, _ := run("plan")
	if !strings.Contains(out, "reuse external volume "+external) {
		t.Fatal(out)
	}
	for i := 0; i < 2; i++ {
		if i == 1 {
			// Force a configuration update, not just an idempotent second up.
			updated := strings.Replace(string(converted), "sleep 3600", "sleep 3601", 1)
			if updated == string(converted) {
				t.Fatal("fixture update did not change command")
			}
			if err := os.WriteFile(filepath.Join(dir, "imported.pkl"), []byte(updated), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if out, err := run("--timeout", testTimeout(), "up"); err != nil {
			t.Fatalf("up %d: %s %v", i+1, out, err)
		}
		out, err := run("exec", "app", "cat", "/data/marker")
		if err != nil || strings.TrimSpace(out) != "seeded-marker" {
			t.Fatalf("marker after up %d = %q, err %v", i+1, out, err)
		}
	}
	runDillDown(t, env.engine, stack, bin, "-f", cfg, "down")
	if !volumeExists(t, env.engine, external) {
		t.Fatal("down removed external volume")
	}
	out = runEngine(t, env.engine, "run", "--rm", "-v", external+":/data:ro", "docker.io/library/busybox:1.36", "cat", "/data/marker")
	if strings.TrimSpace(out) != "seeded-marker" {
		t.Fatalf("marker after down = %q", out)
	}
}
