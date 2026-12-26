//go:build integration

package integration

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A pg-init-like manual job gates a consumer. Its outcome is read back from the
// retained container after a timeout, a cancelled wait and a failed start.
func TestManualJobOutcomeGatesConsumer(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-jobs-%d", time.Now().UnixNano())
	cfg := filepath.Join(t.TempDir(), "compose.pkl")
	job := fmt.Sprintf("dill-job-%x", sha256.Sum256([]byte(stack+"\x00init")))
	write := func(initJob string) {
		t.Helper()
		body := fmt.Sprintf(`amends %q
name = %q
 engine = %q
 jobs {
 ["init"] { image = "docker.io/library/busybox:1.36"; trigger = "manual"; dependsOn { "db" }; %s }
 }
 services {
 ["db"] { image = "docker.io/library/busybox:1.36"; restart = "no"; stopGracePeriod = 1.s; command { "sleep"; "300" } }
 ["app"] {
   image = "docker.io/library/busybox:1.36"
   restart = "no"
   stopGracePeriod = 1.s; command { "sleep"; "300" }
   dependsOn { ["db"] {} }
   hooks { beforeUp { ["init"] {} } }
 }
 }
`, filepath.ToSlash(filepath.Join(root, "dill.pkl")), stack, env.engine, initJob)
		if err := os.WriteFile(cfg, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	expectFailure := func(want string, args ...string) {
		t.Helper()
		out, err := exec.Command(bin, append([]string{"-f", cfg}, args...)...).CombinedOutput()
		if err == nil || !strings.Contains(string(out), want) {
			t.Fatalf("%v: want %q, err=%v output=%s", args, want, err, out)
		}
	}
	containers := func(filter string) string {
		return runEngine(t, env.engine, "ps", "-a", "--filter", filter, "--format", "{{.Names}}")
	}
	appAbsent := func() {
		t.Helper()
		if out := containers("name=" + stack + "_app"); strings.TrimSpace(out) != "" {
			t.Fatalf("consumer created despite the gate: %s", out)
		}
	}

	write(`command = new Listing { "sleep"; "300" }; timeout = 3.s`)
	cleanupStack(t, bin, cfg, stack)
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up", "db")
	expectFailure("dill job init", "up")
	appAbsent()
	expectFailure("timed out", "--timeout", testTimeout(), "job", "init")
	expectFailure("last: failed", "up")

	// Cancelling Dill leaves the job running: no outcome, and no second run.
	write(`command = new Listing { "sleep"; "300" }`)
	expectFailure("outcome unknown", "--timeout", "20s", "job", "init")
	expectFailure("still running", "job", "init", "--retry")
	expectFailure("last: running", "up")
	appAbsent()
	runEngine(t, env.engine, "stop", "-t", "0", job)

	// A job that never starts stays unknown until the operator asks for a retry.
	write(`command = new Listing { "/no-such-command" }`)
	expectFailure("outcome unknown", "job", "init")
	write(`command = new Listing { "true" }`)
	expectFailure("--retry", "job", "init")
	expectFailure("--retry", "up")
	appAbsent()
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "job", "init", "--retry")
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	if strings.TrimSpace(containers("name="+stack+"_app")) == "" {
		t.Fatal("consumer missing after a successful job")
	}

	runDillDown(t, env.engine, stack, bin, "-f", cfg, "down")
	if out := containers("label=dill.job-stack=" + stack); strings.TrimSpace(out) != "" {
		t.Fatalf("down retained job containers: %s", out)
	}
}
