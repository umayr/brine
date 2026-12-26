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

// jobStack is the recipe of one stack whose service runs a seed job first, in a
// directory under the home directory, which an engine in a VM can see.
type jobStack struct {
	engine, bin     string
	dir, stack, cfg string
	schema          string
}

func newJobStack(t *testing.T, prefix string) jobStack {
	t.Helper()
	root := repoRoot(t)
	s := jobStack{bin: dillBinary(t, root), schema: filepath.ToSlash(filepath.Join(root, "dill.pkl"))}
	s.engine = integrationEnv(t).engine
	s.stack = fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if s.dir, err = os.MkdirTemp(home, ".dill-it-"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(s.dir) })
	s.cfg = filepath.Join(s.dir, "compose.pkl")
	return s
}

func (s jobStack) file(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o400); err != nil {
		t.Fatal(err)
	}
}

// write writes a recipe with the given declarations and jobs.
func (s jobStack) write(t *testing.T, declarations, jobs string) {
	t.Helper()
	body := fmt.Sprintf(`amends %q
config {
 name = %q
 engine = %q
 %s
 jobs {
%s
 }
 services {
   ["app"] {
     image = "docker.io/library/busybox:1.36"
     stopGracePeriod = 1.s; command = List("sleep", "300")
     hooks = new { beforeUp { new { job = "seed" } } }
   }
 }
}
`, s.schema, s.stack, s.engine, declarations, jobs)
	if err := os.WriteFile(s.cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (s jobStack) args(command ...string) []string {
	return append([]string{"-f", s.cfg, "--timeout", testTimeout()}, command...)
}

// A job writes to a named volume what it reads from a relative bind. A bind
// source that is missing fails before anything is created.
func TestJobMountsVolumeAndBind(t *testing.T) {
	s := newJobStack(t, "dill-jobmounts")
	s.file(t, filepath.Join(s.dir, "data", "in"), "bound")
	write := func(source string) {
		t.Helper()
		s.write(t, `volumes { ["state"] = new Volume {} }`, fmt.Sprintf(`   ["seed"] {
     image = "docker.io/library/busybox:1.36"
     command = List("sh", "-c", "cat /data/in > /state/out")
     mounts {
       new VolumeMount { volume = "state"; target = "/state" }
       new BindMount { source = %q; target = "/data"; readOnly = true }
     }
   }
   ["check"] {
     image = "docker.io/library/busybox:1.36"
     trigger = "manual"
     command = List("sh", "-c", "test \"$(cat /state/out)\" = bound")
     mounts { new VolumeMount { volume = "state"; target = "/state" } }
   }`, source))
	}
	write("./missing")
	// Registered first, so it runs once the containers are gone.
	t.Cleanup(func() {
		_ = exec.Command(engineBinaryName(s.engine), "volume", "rm", s.stack+"_state").Run()
	})
	cleanupStack(t, s.bin, s.cfg, s.stack)

	out, err := exec.Command(s.bin, s.args("up")...).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "seed") {
		t.Fatalf("missing bind source: err=%v output=%s", err, out)
	}
	if got := runEngine(t, s.engine, "ps", "-a", "--filter", "name="+s.stack+"_app", "--format", "{{.Names}}"); got != "" {
		t.Fatalf("created despite the missing source: %s", got)
	}

	write("./data")
	runDill(t, true, s.bin, s.args("up")...)
	runDill(t, true, s.bin, s.args("job", "check")...)
	runDillDown(t, s.engine, s.stack, s.bin, s.args("down")...)
}

// A job reads a secret file granted to it. The job fails the deployment if the
// file is absent or holds anything else.
func TestJobMountsSecret(t *testing.T) {
	s := newJobStack(t, "dill-jobsecret")
	secrets := filepath.Join(s.dir, "secrets")
	s.file(t, filepath.Join(secrets, s.stack, "token"), "secret")
	t.Setenv("DILL_SECRETS_DIR", secrets)
	s.write(t, `secrets { new { name = "token" } }`, fmt.Sprintf(`   ["seed"] {
     image = "docker.io/library/busybox:1.36"
     command = List("sh", "-c", "test \"$(cat /run/secrets/token)\" = secret")
     secrets { new { name = "token"; target = "/run/secrets/token"; uid = %d; gid = %d } }
   }`, os.Getuid(), os.Getgid()))
	cleanupStack(t, s.bin, s.cfg, s.stack)

	out, err := exec.Command(s.bin, s.args("up")...).CombinedOutput()
	if strings.Contains(string(out), "SECRET_FILES_UNSUPPORTED") {
		t.Skip("the engine cannot mount secret files")
	}
	if err != nil {
		t.Fatalf("up: %v\n%s", err, out)
	}
	runDillDown(t, s.engine, s.stack, s.bin, s.args("down")...)
}

// A volume only a manual job mounts is labelled as the stack's, and a teardown
// that deletes data removes it.
func TestJobOnlyVolumeIsTheStacks(t *testing.T) {
	s := newJobStack(t, "dill-jobvolume")
	volume := s.stack + "_backups"
	s.write(t, `volumes { ["backups"] = new Volume {} }`, `   ["seed"] {
     image = "docker.io/library/busybox:1.36"
     command = List("true")
   }
   ["backup"] {
     image = "docker.io/library/busybox:1.36"
     trigger = "manual"
     command = List("sh", "-c", "date > /backups/last")
     mounts { new VolumeMount { volume = "backups"; target = "/backups" } }
   }`)
	// Registered first, so it runs once the containers are gone.
	t.Cleanup(func() { _ = exec.Command(engineBinaryName(s.engine), "volume", "rm", volume).Run() })
	cleanupStack(t, s.bin, s.cfg, s.stack)

	runDill(t, true, s.bin, s.args("up")...)
	runDill(t, true, s.bin, s.args("job", "backup")...)
	labels := `{{index .Labels "dill.managed"}} {{index .Labels "dill.stack"}}`
	if got := runEngine(t, s.engine, "volume", "inspect", "--format", labels, volume); got != "true "+s.stack {
		t.Fatalf("labels of %s: %q", volume, got)
	}
	runDill(t, true, s.bin, s.args("teardown", "--yes", "--delete-volumes")...)
	if out, err := runEngineRaw(t, s.engine, "volume", "inspect", volume); err == nil {
		t.Fatalf("the volume was kept: %s", out)
	}
}
