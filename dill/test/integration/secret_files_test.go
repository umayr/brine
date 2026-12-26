//go:build integration

// Secret files: up mounts the target's files, and refuses before any change
// when one does not satisfy its grant.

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

const secretFileValue = "SENTINEL-integration\nsecond line"

func TestSecretFiles(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	secrets := filepath.Join(base, "secrets")
	t.Setenv("DILL_SECRETS_DIR", secrets)
	stack := fmt.Sprintf("dill-secrets-%s-%d", env.engine, time.Now().UnixNano())
	cfg := filepath.Join(base, "compose.pkl")
	uid, gid := os.Getuid(), os.Getgid()
	write := func(t *testing.T, owner int) {
		t.Helper()
		body := fmt.Sprintf(`amends %q
config {
  name = %q
  engine = %q
  secrets { new { name = "api" } }
  jobs { ["bye"] { image = "docker.io/library/busybox:1.36"; command = List("true") } }
  services {
    ["app"] {
      hooks { beforeDown { new { job = "bye" } } }
      image = "docker.io/library/busybox:1.36"; pullPolicy = "missing"; stopGracePeriod = 1.s; command = List("sleep", "300")
      secrets { new { name = "api"; target = "/run/secrets/api"; uid = %d; gid = %d } }
    }
  }
}
`, filepath.ToSlash(filepath.Join(root, "dill.pkl")), stack, env.engine, owner, gid)
		if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(t, uid)
	file := filepath.Join(secrets, stack, "api")
	store := func(t *testing.T, value string) {
		t.Helper()
		cmd := exec.Command(bin, "secrets", "write", "-p", stack, "--name", "api", "--uid", fmt.Sprint(uid), "--gid", fmt.Sprint(gid), "--mode", "0400")
		cmd.Stdin = strings.NewReader(value)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("secrets write: %v\n%s", err, out)
		}
	}
	dill := func(t *testing.T, args ...string) (string, error) {
		t.Helper()
		out, err := exec.Command(bin, append([]string{"-f", cfg, "--timeout", testTimeout()}, args...)...).CombinedOutput()
		if strings.Contains(string(out), "SENTINEL") {
			t.Fatalf("%v printed a value", args)
		}
		return string(out), err
	}
	refused := func(t *testing.T, want string, args ...string) {
		t.Helper()
		before := engineSnapshot(t, env.engine)
		out, err := dill(t, args...)
		if err == nil || !strings.Contains(out, want) {
			t.Fatalf("%v: err=%v output=%s", args, err, out)
		}
		if after := engineSnapshot(t, env.engine); after != before {
			t.Fatalf("%v changed the engine:\n%s\n---\n%s", args, before, after)
		}
	}
	cleanupStack(t, bin, cfg, stack)

	refused(t, "SECRET_FILE_UNAVAILABLE: Secret files unavailable: api (missing).", "up")
	store(t, secretFileValue)
	if env.engine == "podman" && runEngine(t, env.engine, "info", "--format", "{{.Host.Security.Rootless}}") == "true" {
		refused(t, "SECRET_FILES_UNSUPPORTED", "up")
		return
	}

	if out, err := dill(t, "up"); err != nil {
		t.Fatalf("up: %v\n%s", err, out)
	}
	read := func() string {
		out, err := exec.Command(engineBinaryName(env.engine), "exec", stack+"_app", "cat", "/run/secrets/api").Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if read() != secretFileValue {
		t.Fatal("container does not see the file bytes")
	}
	label := func(name string) string {
		return runEngine(t, env.engine, "inspect", "--format", fmt.Sprintf("{{index .Config.Labels %q}}", name), stack+"_app")
	}
	if label("dill.secret-files") != "1" || label("dill.secret-enabled") == "true" {
		t.Fatal("unexpected secret labels")
	}
	if out, err := dill(t, "plan"); err != nil {
		t.Fatalf("plan is not clean: %v\n%s", err, out)
	}
	for _, args := range [][]string{{"cutover"}, {"diagnostics", "--output", filepath.Join(t.TempDir(), "report.tar.gz")}} {
		if out, err := dill(t, args...); err != nil || strings.Contains(out, secretFileValue) {
			t.Fatalf("%s: %v\n%s", args[0], err, out)
		}
	}

	hash := label("dill.config-hash")
	store(t, "rotated")
	out, err := dill(t, "plan", "--format", "json")
	if err == nil || !strings.Contains(out, "secret_files") || strings.Contains(out, hash) || strings.Contains(out, "rotated") {
		t.Fatalf("content change plan: err=%v output=%s", err, out)
	}
	if out, err := dill(t, "up"); err != nil {
		t.Fatalf("rotating up: %v\n%s", err, out)
	}
	if read() != "rotated" {
		t.Fatal("container was not recreated with the new content")
	}

	for _, command := range []string{"start", "restart"} {
		if out, err := dill(t, command); err != nil {
			t.Fatalf("%s: %v\n%s", command, err, out)
		}
	}

	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	refused(t, "api (mode_mismatch)", "up", "--force-recreate")
	if err := os.Chmod(file, 0o400); err != nil {
		t.Fatal(err)
	}
	write(t, uid+1)
	refused(t, "api (owner_mismatch)", "up")
	write(t, uid)
	if err := os.Rename(file, file+"-real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file+"-real", file); err != nil {
		t.Fatal(err)
	}
	refused(t, "api (symlink)", "up", "--force-recreate")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"up", "start", "restart"} {
		refused(t, "api (missing)", command)
	}

	// Removal must not depend on the files.
	runDillDown(t, env.engine, stack, bin, "-f", cfg, "down")
	if left := runEngine(t, env.engine, "ps", "-aq", "--filter", "label=dill.stack="+stack); left != "" {
		t.Fatal("down left containers:", left)
	}

	// A broker-managed container keeps the whole stack on the broker path.
	store(t, secretFileValue)
	runEngine(t, env.engine, "create", "--name", stack+"_app", "--label", "dill.managed=true", "--label", "dill.stack="+stack,
		"--label", "dill.service=app", "--label", "dill.secret-enabled=true", "docker.io/library/busybox:1.36", "sleep", "300")
	t.Cleanup(func() { _, _ = runEngineRaw(t, env.engine, "rm", "-f", stack+"_app") })
	for _, command := range []string{"up", "start", "stop", "down"} {
		refused(t, "Secret configuration or source unavailable.", command)
	}
	runEngine(t, env.engine, "rm", "-f", stack+"_app")
}
