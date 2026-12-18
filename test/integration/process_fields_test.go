//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type processFixture struct {
	root, stack, engine, cfg string
}

func (f processFixture) write(t *testing.T, body string) {
	t.Helper()
	src := fmt.Sprintf(`amends "%s"
config {
  name = "%s"
  engine = "%s"
  services {
    ["app"] {
      image = "docker.io/library/busybox:1.36"
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
%s
    }
  }
}
`, filepath.ToSlash(filepath.Join(f.root, "dill.pkl")), f.stack, f.engine, body)
	if err := os.WriteFile(f.cfg, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f processFixture) containerID(t *testing.T) string {
	t.Helper()
	return runEngine(t, f.engine, "inspect", "--format", "{{.Id}}", f.stack+"_app")
}

func (f processFixture) hostConfig(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	var hc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(runEngine(t, f.engine, "inspect", "--format", "{{json .HostConfig}}", f.stack+"_app")), &hc); err != nil {
		t.Fatal(err)
	}
	return hc
}

func (f processFixture) workingDir(t *testing.T) string {
	t.Helper()
	return runEngine(t, f.engine, "inspect", "--format", "{{.Config.WorkingDir}}", f.stack+"_app")
}

func (f processFixture) exec(t *testing.T, script string) string {
	t.Helper()
	return runEngine(t, f.engine, "exec", f.stack+"_app", "sh", "-c", script)
}

func hostPlatform() string {
	switch runtime.GOARCH {
	case "amd64":
		return "linux/amd64"
	case "arm64":
		return "linux/arm64"
	}
	return ""
}

func TestDillProcessFields(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	f := processFixture{root: root, engine: env.engine, cfg: filepath.Join(t.TempDir(), "compose.pkl"),
		stack: fmt.Sprintf("dill-it-%s-process-%d", env.engine, time.Now().UnixNano())}
	platform := ""
	if p := hostPlatform(); p != "" {
		platform = fmt.Sprintf("platform = %q", p)
	}
	fields := func(workingDir string, noexec bool) string {
		return fmt.Sprintf(`
      readOnlyRootFilesystem = true
      groupAdd { 65532; 10 }
      %s
      workingDir = "%s"
      extraHosts {
        new { hostname = "db.example.test"; address = "10.1.2.3" }
        new { hostname = "db.example.test"; address = "::1" }
        new { hostname = "gw.example.test"; address = "host-gateway" }
      }
      logging = new JsonFileLogging { maxSize = 10.mib }
      mounts {
        new TmpfsMount { target = "/scratch"; size = 8.mib; mode = 0o750; noexec = %t }
        new TmpfsMount { target = "/plain" }
        new TmpfsMount { target = "/open"; nosuid = false; nodev = false; noexec = false }
      }`, platform, workingDir, noexec)
	}
	cleanupStack(t, bin, f.cfg, f.stack)

	// Create with every field set and read it back from the engine.
	f.write(t, fields("/scratch", true))
	runDill(t, true, bin, "-f", f.cfg, "--timeout", testTimeout(), "up")
	hc := f.hostConfig(t)
	var readOnly bool
	var groups, hosts []string
	var logConfig struct {
		Type   string
		Config map[string]string
	}
	for key, dst := range map[string]any{"ReadonlyRootfs": &readOnly, "GroupAdd": &groups, "ExtraHosts": &hosts, "LogConfig": &logConfig} {
		if err := json.Unmarshal(hc[key], dst); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
	}
	if !readOnly || strings.Join(groups, ",") != "65532,10" || f.workingDir(t) != "/scratch" {
		t.Fatalf("readOnly=%v groups=%v workingDir=%q", readOnly, groups, f.workingDir(t))
	}
	if strings.Join(hosts, ",") != "db.example.test:10.1.2.3,db.example.test:::1,gw.example.test:host-gateway" {
		t.Fatalf("extra hosts = %v", hosts)
	}
	if logConfig.Type != "json-file" {
		t.Fatalf("log config = %+v", logConfig)
	}
	if env.engine == "docker" && logConfig.Config["max-size"] != "10485760" {
		t.Fatalf("log config = %+v", logConfig)
	}
	if platform != "" {
		image := runEngine(t, env.engine, "inspect", "--format", "{{.Image}}", f.stack+"_app")
		arch := runEngine(t, env.engine, "image", "inspect", "--format", "{{.Os}}/{{.Architecture}}", image)
		if arch != hostPlatform() {
			t.Fatalf("image platform = %q", arch)
		}
	}
	// Runtime evidence from inside the container, not only inspect.
	if out := f.exec(t, "id -G"); !strings.Contains(" "+out+" ", " 65532 ") || !strings.Contains(" "+out+" ", " 10 ") {
		t.Fatalf("id -G = %q", out)
	}
	if out := f.exec(t, "touch /rootfs-probe 2>&1 || echo read-only"); !strings.Contains(out, "read-only") && !strings.Contains(strings.ToLower(out), "read-only file system") {
		t.Fatalf("root filesystem is writable: %q", out)
	}
	if out := f.exec(t, "grep -q db.example.test /etc/hosts && grep -q gw.example.test /etc/hosts && echo present"); out != "present" {
		t.Fatalf("/etc/hosts lacks the extra hosts: %q", out)
	}
	mountOptions := func(target string) string {
		return f.exec(t, fmt.Sprintf("grep ' %s ' /proc/mounts", target))
	}
	if opts := mountOptions("/scratch"); !strings.Contains(opts, "noexec") || !strings.Contains(opts, "nosuid") || !strings.Contains(opts, "nodev") || !strings.Contains(opts, "size=8192k") {
		t.Fatalf("/scratch mount = %q", opts)
	}
	if mode := f.exec(t, "stat -c %a /scratch"); mode != "750" {
		t.Fatalf("/scratch mode = %q", mode)
	}
	if opts := mountOptions("/plain"); !strings.Contains(opts, "noexec") || !strings.Contains(opts, "nosuid") || !strings.Contains(opts, "nodev") {
		t.Fatalf("/plain mount = %q", opts)
	}
	if opts := mountOptions("/open"); strings.Contains(opts, "noexec") || strings.Contains(opts, "nosuid") || strings.Contains(opts, "nodev") {
		t.Fatalf("/open mount = %q", opts)
	}
	assertNoopPlan(t, bin, f.cfg, 1)

	// Changing a field replaces the container.
	first := f.containerID(t)
	f.write(t, fields("/plain", true))
	if out := runDill(t, false, bin, "-f", f.cfg, "plan", "--format", "json"); !strings.Contains(out, `"workingDir"`) {
		t.Fatalf("expected workingDir drift: %s", out)
	}
	runDill(t, true, bin, "-f", f.cfg, "--timeout", testTimeout(), "up")
	second := f.containerID(t)
	if second == first || f.workingDir(t) != "/plain" {
		t.Fatalf("container not replaced: %s -> %s, workingDir %q", first, second, f.workingDir(t))
	}
	assertNoopPlan(t, bin, f.cfg, 1)
	f.write(t, fields("/plain", false))
	if out := runDill(t, false, bin, "-f", f.cfg, "plan", "--format", "json"); !strings.Contains(out, `"tmpfs./scratch"`) {
		t.Fatalf("expected tmpfs drift: %s", out)
	}
	runDill(t, true, bin, "-f", f.cfg, "--timeout", testTimeout(), "up")
	if f.containerID(t) == second || strings.Contains(mountOptions("/scratch"), "noexec") {
		t.Fatalf("tmpfs change was not applied: %q", mountOptions("/scratch"))
	}
	assertNoopPlan(t, bin, f.cfg, 1)

	// Unsetting every field replaces the container once and settles.
	third := f.containerID(t)
	f.write(t, "")
	runDill(t, true, bin, "-f", f.cfg, "--timeout", testTimeout(), "up")
	hc = f.hostConfig(t)
	if f.containerID(t) == third || string(hc["ReadonlyRootfs"]) != "false" || f.workingDir(t) == "/plain" {
		t.Fatalf("fields not removed: readonly=%s workingDir=%q", hc["ReadonlyRootfs"], f.workingDir(t))
	}
	assertNoopPlan(t, bin, f.cfg, 1)
	unchanged := f.containerID(t)
	runDill(t, true, bin, "-f", f.cfg, "--timeout", testTimeout(), "up")
	if f.containerID(t) != unchanged {
		t.Fatal("an unchanged configuration replaced the container")
	}
}

func TestDillLoggingByEngine(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	f := processFixture{root: root, engine: env.engine, cfg: filepath.Join(t.TempDir(), "compose.pkl"),
		stack: fmt.Sprintf("dill-it-%s-logging-%d", env.engine, time.Now().UnixNano())}
	cleanupStack(t, bin, f.cfg, f.stack)

	if env.engine == "podman" {
		// Rejected before any mutation: no container is created.
		for _, logging := range []string{
			`logging = new LocalLogging { maxSize = 1.mib }`,
			`logging = new JsonFileLogging { maxSize = 1.mib; maxFile = 2 }`,
			`logging = new JsonFileLogging { maxSize = 1.mib; compress = true }`,
		} {
			f.write(t, logging)
			out, err := exec.Command(bin, "-f", f.cfg, "--timeout", testTimeout(), "up").CombinedOutput()
			if err == nil || !strings.Contains(string(out), "podman adapter") {
				t.Fatalf("podman accepted %s: %v\n%s", logging, err, out)
			}
			if names := stackContainerNames(t, env.engine, f.stack); names != "" {
				t.Fatalf("containers created before the rejection: %s", names)
			}
		}
		return
	}
	f.write(t, `logging = new LocalLogging { maxSize = 1.mib; maxFile = 4; compress = true }`)
	runDill(t, true, bin, "-f", f.cfg, "--timeout", testTimeout(), "up")
	var logConfig struct {
		Type   string
		Config map[string]string
	}
	if err := json.Unmarshal([]byte(runEngine(t, env.engine, "inspect", "--format", "{{json .HostConfig.LogConfig}}", f.stack+"_app")), &logConfig); err != nil {
		t.Fatal(err)
	}
	if logConfig.Type != "local" || logConfig.Config["max-size"] != "1048576" || logConfig.Config["max-file"] != "4" || logConfig.Config["compress"] != "true" {
		t.Fatalf("log config = %+v", logConfig)
	}
	assertNoopPlan(t, bin, f.cfg, 1)
	first := f.containerID(t)
	f.write(t, `logging = new LocalLogging { maxSize = 1.mib; maxFile = 5; compress = true }`)
	runDill(t, true, bin, "-f", f.cfg, "--timeout", testTimeout(), "up")
	if f.containerID(t) == first {
		t.Fatal("logging change did not replace the container")
	}
	assertNoopPlan(t, bin, f.cfg, 1)
}
