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

// A job writes to a named volume what it reads from a relative bind and from a
// secret file. A bind source that is missing fails before anything is created.
func TestJobMountsVolumeBindAndSecret(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-jobmounts-%d", time.Now().UnixNano())
	// Under the home directory, which an engine in a VM can see.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(home, ".dill-it-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	secrets := filepath.Join(dir, "secrets")
	for path, body := range map[string]string{
		filepath.Join(dir, "data", "in"):       "bound-",
		filepath.Join(secrets, stack, "token"): "secret",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("DILL_SECRETS_DIR", secrets)
	cfg := filepath.Join(dir, "compose.pkl")
	write := func(source string) {
		t.Helper()
		body := fmt.Sprintf(`amends %q
config {
 name = %q
 engine = %q
 volumes { ["state"] = new Volume {} }
 secrets { new { name = "token" } }
 jobs {
   ["seed"] {
     image = "docker.io/library/busybox:1.36"
     command = List("sh", "-c", "cat /data/in /run/secrets/token > /state/out")
     mounts {
       new VolumeMount { volume = "state"; target = "/state" }
       new BindMount { source = %q; target = "/data"; readOnly = true }
     }
     secrets { new { name = "token"; target = "/run/secrets/token"; uid = %d; gid = %d } }
   }
   ["check"] {
     image = "docker.io/library/busybox:1.36"
     trigger = "manual"
     command = List("sh", "-c", "test \"$(cat /state/out)\" = bound-secret")
     mounts { new VolumeMount { volume = "state"; target = "/state" } }
   }
 }
 services {
   ["app"] {
     image = "docker.io/library/busybox:1.36"
     command = List("sleep", "300")
     hooks = new { beforeUp { new { job = "seed" } } }
   }
 }
}
`, filepath.ToSlash(filepath.Join(root, "dill.pkl")), stack, env.engine, source, os.Getuid(), os.Getgid())
		if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("./missing")
	// Registered first, so it runs once the containers are gone.
	t.Cleanup(func() {
		_ = exec.Command(engineBinaryName(env.engine), "volume", "rm", stack+"_state").Run()
	})
	cleanupStack(t, bin, cfg, stack)

	created := func() string {
		return runEngine(t, env.engine, "ps", "-a", "--filter", "name="+stack+"_app", "--format", "{{.Names}}")
	}
	out, err := exec.Command(bin, "-f", cfg, "--timeout", testTimeout(), "up").CombinedOutput()
	if strings.Contains(string(out), "secret files") && strings.Contains(string(out), "support") {
		t.Skip("the engine cannot mount secret files")
	}
	if err == nil || !strings.Contains(string(out), "seed") {
		t.Fatalf("missing bind source: err=%v output=%s", err, out)
	}
	if got := created(); got != "" {
		t.Fatalf("created despite the missing source: %s", got)
	}

	write("./data")
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "job", "check")
	runDillDown(t, env.engine, stack, bin, "-f", cfg, "down")
}
