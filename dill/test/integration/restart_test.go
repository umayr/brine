//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The retry limit reaches the engine, is read back, and only a change to it
// replaces the container.
func TestDillRestartRetries(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	f := processFixture{root: root, engine: env.engine, cfg: filepath.Join(t.TempDir(), "compose.pkl"),
		stack: fmt.Sprintf("dill-it-%s-restart-%d", env.engine, time.Now().UnixNano())}
	cleanupStack(t, bin, f.cfg, f.stack)

	write := func(limit string) {
		f.write(t, `      restart = "on-failure"`+"\n"+limit)
	}
	check := func(want int) {
		t.Helper()
		var policy struct {
			Name              string
			MaximumRetryCount int
		}
		if err := json.Unmarshal(f.hostConfig(t)["RestartPolicy"], &policy); err != nil {
			t.Fatal(err)
		}
		if policy.Name != "on-failure" || policy.MaximumRetryCount != want {
			t.Fatalf("restart policy = %+v, want on-failure with %d retries", policy, want)
		}
	}
	up := func() {
		t.Helper()
		runDill(t, true, bin, "-f", f.cfg, "--timeout", testTimeout(), "up")
	}
	plan := func() string {
		t.Helper()
		return runDill(t, false, bin, "-f", f.cfg, "plan")
	}

	write(`      restartRetries = 3`)
	up()
	check(3)
	id := f.containerID(t)
	if out := plan(); strings.Contains(out, "restart:") {
		t.Fatalf("unchanged retry limit drifted:\n%s", out)
	}
	up()
	if got := f.containerID(t); got != id {
		t.Fatalf("unchanged retry limit replaced the container: %s -> %s", id, got)
	}

	write(`      restartRetries = 5`)
	if out := plan(); !strings.Contains(out, "on-failure:3") || !strings.Contains(out, "on-failure:5") {
		t.Fatalf("plan does not show the retry limit change:\n%s", out)
	}
	up()
	check(5)

	write("")
	up()
	check(0)
	id = f.containerID(t)
	up()
	if got := f.containerID(t); got != id {
		t.Fatalf("unlimited retries replaced the container: %s -> %s", id, got)
	}
}

// A service that exits for good fails `up` at once. The check never passes, so
// the service cannot be seen as ready before it exits.
func TestDillUpFailsFastOnExitedService(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	for _, exit := range []int{0, 7} {
		stack := fmt.Sprintf("dill-it-%s-exited-%d", env.engine, time.Now().UnixNano())
		cfg := filepath.Join(t.TempDir(), "compose.pkl")
		body := fmt.Sprintf(`amends "%s"
config {
  name = %q
  engine = %q
  services {
    ["once"] {
      image = "docker.io/library/busybox:1.36"
      restart = "no"
      command = List("sh", "-c", "sleep 2; exit %d")
      healthcheck { test = new ShellTest { script = "false" }; interval = 300.s; startPeriod = 300.s }
    }
  }
}
`, filepath.Join(root, "dill.pkl"), stack, env.engine, exit)
		if err := os.WriteFile(cfg, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		cleanupStack(t, bin, cfg, stack)
		started := time.Now()
		out, err := exec.Command(bin, "-f", cfg, "--timeout", "3m", "up").CombinedOutput()
		if took := time.Since(started); took > 90*time.Second {
			t.Fatalf("exit %d: up took %s:\n%s", exit, took, out)
		}
		want := fmt.Sprintf("exited with status %d", exit)
		// The log line quotes the error, escaping the quotes around the name.
		got := strings.ReplaceAll(string(out), `\"`, `"`)
		if err == nil || !strings.Contains(got, `service "once"`) || !strings.Contains(got, want) {
			t.Fatalf("exit %d: up = %v, want service and %q:\n%s", exit, err, want, out)
		}
	}
}

// A `completed` dependency that exits at once is read from its exit, never
// from readiness.
func TestDillCompletedDependencyExitsAtOnce(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-it-%s-prep-%d", env.engine, time.Now().UnixNano())
	cfg := filepath.Join(t.TempDir(), "compose.pkl")
	body := fmt.Sprintf(`amends "%s"
config {
  name = %q
  engine = %q
  services {
    ["prep"] {
      image = "docker.io/library/busybox:1.36"
      restart = "no"
      command = List("true")
    }
    ["app"] {
      image = "docker.io/library/busybox:1.36"
      stopGracePeriod = 1.s; command = List("sleep", "300")
      dependsOn { new Dependency { service = "prep"; condition = "completed" } }
    }
  }
}
`, filepath.Join(root, "dill.pkl"), stack, env.engine)
	if err := os.WriteFile(cfg, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	cleanupStack(t, bin, cfg, stack)
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	if state := containerState(t, env.engine, stack+"_app"); state != "running" {
		t.Fatalf("app is %s", state)
	}
}
