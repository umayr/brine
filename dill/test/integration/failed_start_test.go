//go:build integration

package integration

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDillRealEngineFailedStartKeepsSiblings(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-failstart-%s-%d", env.engine, time.Now().UnixNano())
	cfg := filepath.Join(t.TempDir(), "compose.pkl")
	writeConfig(t, cfg, root, env.engine, stack, "seed")
	cleanupStack(t, bin, cfg, stack)
	// Ensure the test image is present using the same engine and normal pull policy.
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	runDillDown(t, env.engine, stack, bin, "-f", cfg, "down")
	blocker := stack + "-blocker"
	t.Cleanup(func() { _, _ = runEngineRaw(t, env.engine, "rm", "-f", blocker) })
	runEngine(t, env.engine, "run", "-d", "--name", blocker, "-p", "127.0.0.1::8080", "docker.io/library/busybox:1.36", "sleep", "300")
	address := runEngine(t, env.engine, "port", blocker, "8080/tcp")
	_, port, err := net.SplitHostPort(strings.TrimSpace(strings.Split(address, "\n")[0]))
	if err != nil {
		t.Fatalf("parse port %q: %v", address, err)
	}
	body := fmt.Sprintf(`amends "%s"
config {
 name = "%s"
 engine = "%s"
 services {
  ["good"] {
   image = "docker.io/library/busybox:1.36"
   pullPolicy = "missing"
   stopGracePeriod = 1.s; command = List("sleep", "300")
  }
  ["bad"] {
   image = "docker.io/library/busybox:1.36"
   pullPolicy = "missing"
   dependsOn { new Dependency { service = "good" } }
   ports { new Port { target = 8080; published = %s; hostIp = "127.0.0.1" } }
   stopGracePeriod = 1.s; command = List("sleep", "300")
  }
 }
}
`, filepath.ToSlash(filepath.Join(root, "dill.pkl")), stack, env.engine, port)
	if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(bin, "-f", cfg, "--timeout", testTimeout(), "up").CombinedOutput()
	if err == nil {
		t.Fatalf("expected port conflict, got success: %s", out)
	}
	message := strings.ToLower(string(out))
	if !strings.Contains(message, "port") && !strings.Contains(message, "proxy already running") {
		t.Fatalf("expected port-conflict error: %s", out)
	}
	// The one the engine refused to start is gone; its healthy sibling stays.
	if got := stackContainerNames(t, env.engine, stack); got != stack+"_good" {
		t.Fatalf("containers after a failed start = %q, want only the healthy one\n%s", got, out)
	}
	if got := containerState(t, env.engine, blocker); got != "running" {
		t.Fatalf("foreign blocker state = %q", got)
	}
	// With the port free, the next up finishes the job and keeps the sibling.
	good := runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", stack+"_good")
	runEngine(t, env.engine, "rm", "-f", blocker)
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	if got := containerState(t, env.engine, stack+"_bad"); got != "running" {
		t.Fatalf("second up left the failed service %q", got)
	}
	if got := runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", stack+"_good"); got != good {
		t.Fatal("second up replaced the healthy container")
	}
}
