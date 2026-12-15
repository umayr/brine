//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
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
