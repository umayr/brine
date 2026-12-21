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

// A failed up --rollback leaves the very containers that ran before, with
// their published port, and nothing set aside.
func TestDillUpRollback(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-rollback-%s-%d", env.engine, time.Now().UnixNano())
	cfg := filepath.Join(t.TempDir(), "compose.pkl")
	// A fixed port: the replacement and the restored container both need it free.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	write := func(version, health string) {
		t.Helper()
		body := fmt.Sprintf(`amends "%s"
config {
 name = "%s"
 engine = "%s"
 services {
  ["db"] {
   image = "docker.io/library/busybox:1.36"
   environment { ["VERSION"] = "%s" }
   ports { new Port { target = 8080; published = %d; hostIp = "127.0.0.1" } }
   command = List("sh", "-c", "trap 'exit 0' TERM; while :; do sleep 1; done")
  }
  ["web"] {
   image = "docker.io/library/busybox:1.36"
   dependsOn { new Dependency { service = "db" } }
   environment { ["VERSION"] = "%s" }
   healthcheck { test = new ExecTest { argv { "%s" } }; interval = 1.s; timeout = 5.s; retries = 2 }
   command = List("sh", "-c", "trap 'exit 0' TERM; while :; do sleep 1; done")
  }
 }
}
`, filepath.ToSlash(filepath.Join(root, "dill.pkl")), stack, env.engine, version, port, version, health)
		if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ids := func() string {
		return runEngine(t, env.engine, "inspect", "--format", "{{.Id}} {{.State.Running}}", stack+"_db", stack+"_web")
	}
	names := func() int { return len(strings.Fields(stackContainerNames(t, env.engine, stack))) }

	write("1", "true")
	cleanupStack(t, bin, cfg, stack)
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	before := ids()

	// db is ready before web fails, and must come back too.
	write("2", "false")
	out, err := exec.Command(bin, "-f", cfg, "--timeout", testTimeout(), "up", "--rollback").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "rolled back: db, web restored") {
		t.Fatalf("expected a rollback: %v\n%s", err, out)
	}
	if after := ids(); after != before {
		t.Fatalf("containers changed\nbefore: %s\nafter: %s", before, after)
	}
	if n := names(); n != 2 {
		t.Fatalf("%d containers after the rollback", n)
	}

	// The next good update replaces both and leaves nothing behind.
	write("3", "true")
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up", "--rollback")
	good := ids()
	if good == before || strings.Contains(good, "false") || names() != 2 {
		t.Fatalf("update did not replace the containers: %s", good)
	}

	// A process killed between the rename and the create: plan and up refuse,
	// and recover puts the previous container back.
	runEngine(t, env.engine, "stop", stack+"_db")
	runEngine(t, env.engine, "rename", stack+"_db", stack+"_db.dill-previous")
	for _, command := range []string{"plan", "up"} {
		out, err := exec.Command(bin, "-f", cfg, "--timeout", testTimeout(), command).CombinedOutput()
		if err == nil || !strings.Contains(string(out), "dill recover") {
			t.Fatalf("%s did not refuse: %v\n%s", command, err, out)
		}
	}
	runDill(t, true, bin, "-f", cfg, "recover", "--previous")
	if after := ids(); after != good {
		t.Fatalf("recover gave other containers\nbefore: %s\nafter: %s", good, after)
	}
}
