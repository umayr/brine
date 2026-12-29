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
)

// A job run right after the service it needs was restarted waits until that is
// healthy again. One that is stopped is not waited for.
func TestJobWaitsForAServiceThatStarts(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-wait-%d", time.Now().UnixNano())
	cfg := filepath.Join(t.TempDir(), "compose.pkl")
	body := fmt.Sprintf(`amends %q
name = %q
engine = %q
jobs { ["report"] { image = "docker.io/library/busybox:1.36"; command { "true" }; trigger = "manual"; dependsOn { "db" } } }
services {
  ["db"] {
    image = "docker.io/library/busybox:1.36"
    stopGracePeriod = 1.s
    command { "sh"; "-c"; "rm -f /tmp/up; sleep 5; touch /tmp/up; exec sleep 300" }
    healthcheck { test { "test"; "-f"; "/tmp/up" }; interval = 1.s; timeout = 5.s; startPeriod = 60.s; retries = 3 }
  }
}
`, filepath.ToSlash(filepath.Join(root, "dill.pkl")), stack, env.engine)
	if err := os.WriteFile(cfg, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	cleanupStack(t, bin, cfg, stack)
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	db := strings.TrimSpace(runEngine(t, env.engine, "ps", "--filter", "label=dill.stack="+stack, "--format", "{{.Names}}"))
	for range 2 {
		runEngine(t, env.engine, "restart", "-t", "1", db)
		began := time.Now()
		runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "job", "report")
		if took := time.Since(began); took < 2*time.Second {
			t.Fatalf("the job ran %s after the restart, before the service was healthy", took)
		}
	}
	runEngine(t, env.engine, "stop", "-t", "1", db)
	out, err := exec.Command(bin, "-f", cfg, "--timeout", testTimeout(), "job", "report").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "is stopped") {
		t.Fatalf("a job whose service is stopped: err=%v output=%s", err, out)
	}
}
