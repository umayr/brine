//go:build integration

// Probes: `up` creates, without starting, each changing service's container spec
// before it touches anything that runs.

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

type probeStack struct {
	engine, stack, bin, dir, cfg, root string
}

// newProbeStack starts "dep" and "app" (app depends on dep).
func newProbeStack(t *testing.T, label string) probeStack {
	t.Helper()
	env := integrationEnv(t)
	s := probeStack{engine: env.engine, root: repoRoot(t), dir: t.TempDir()}
	s.bin = dillBinary(t, s.root)
	s.stack = fmt.Sprintf("dill-probe%s-%s-%d", label, env.engine, time.Now().UnixNano())
	s.cfg = filepath.Join(s.dir, "compose.pkl")
	writePartialConfig(t, s.cfg, s.root, env.engine, s.stack, false)
	cleanupStack(t, s.bin, s.cfg, s.stack)
	runDill(t, true, s.bin, "-f", s.cfg, "--timeout", testTimeout(), "up")
	return s
}

// change rewrites the config so that app has the given extra properties.
func (s probeStack) change(t *testing.T, app string) {
	t.Helper()
	body := fmt.Sprintf(`amends %q
config {
  name = %q
  engine = %q
  services {
    ["dep"] { image = "docker.io/library/busybox:1.36"; pullPolicy = "missing"; command = List("sleep", "300") }
    ["app"] {
      command = List("sleep", "300")
      dependsOn { new Dependency { service = "dep" } }
      %s
    }
  }
}
`, filepath.ToSlash(filepath.Join(s.root, "dill.pkl")), s.stack, s.engine, app)
	if err := os.WriteFile(s.cfg, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (s probeStack) ids(t *testing.T) string {
	t.Helper()
	return runEngine(t, s.engine, "inspect", "--format", "{{.Id}} {{.State.Status}}", s.stack+"_dep", s.stack+"_app")
}

func (s probeStack) probes(t *testing.T) string {
	t.Helper()
	return runEngine(t, s.engine, "ps", "-aq", "--filter", "label=dill.probe="+s.stack)
}

func volumeCount(t *testing.T, engine string) int {
	t.Helper()
	return len(strings.Fields(runEngine(t, engine, "volume", "ls", "-q")))
}

// volumeImage builds a local image whose VOLUME line gives every container an
// anonymous volume.
func volumeImage(t *testing.T, engine string) string {
	t.Helper()
	image := fmt.Sprintf("localhost/dill-probe-volume:%d", time.Now().UnixNano())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM docker.io/library/busybox:1.36\nVOLUME /anonymous\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runEngine(t, engine, "build", "-t", image, dir)
	t.Cleanup(func() { _ = exec.Command(engineBinaryName(engine), "rmi", "-f", image).Run() })
	return image
}

// refused runs an `up` that must fail without stopping, removing or creating
// anything, and returns its output.
func (s probeStack) refused(t *testing.T) string {
	t.Helper()
	before, volumes := s.ids(t), volumeCount(t, s.engine)
	out, err := exec.Command(s.bin, "-f", s.cfg, "--timeout", testTimeout(), "up").CombinedOutput()
	if err == nil {
		t.Fatalf("up succeeded: %s", out)
	}
	if after := s.ids(t); after != before {
		t.Fatalf("containers changed: %q, want %q\n%s", after, before, out)
	}
	if got := s.probes(t); got != "" {
		t.Fatalf("probes left behind: %s", got)
	}
	if got := volumeCount(t, s.engine); got != volumes {
		t.Fatalf("volumes = %d, want %d", got, volumes)
	}
	return string(out)
}

func TestConformanceMissingBindSourceStopsBeforeDisruption(t *testing.T) {
	s := newProbeStack(t, "bind")
	source := filepath.Join(s.dir, "absent")
	image := volumeImage(t, s.engine)
	s.change(t, fmt.Sprintf(`image = %q; pullPolicy = "never"; mounts { new BindMount { source = %q; target = "/data" } }`, image, source))
	out := s.refused(t)
	if !strings.Contains(out, `service "app": the engine rejected mounts[0]`) || strings.Contains(out, source) {
		t.Fatalf("want the service and field without the path: %s", out)
	}
	if _, err := os.Stat(source); !os.IsNotExist(err) {
		t.Fatalf("the missing bind source was created: %v", err)
	}

	// The same spec applies once the path exists, leaving only the real
	// container's anonymous volume.
	if err := os.Mkdir(source, 0o755); err != nil {
		t.Fatal(err)
	}
	volumes := volumeCount(t, s.engine)
	runDill(t, true, s.bin, "-f", s.cfg, "--timeout", testTimeout(), "up")
	if got := s.probes(t); got != "" {
		t.Fatalf("probes left behind: %s", got)
	}
	if got := volumeCount(t, s.engine); got != volumes+1 {
		t.Fatalf("volumes = %d, want %d", got, volumes+1)
	}
	runEngine(t, s.engine, "rm", "-f", "-v", s.stack+"_app")
}

// Podman resolves a device when it creates the container, so the probe catches a
// bad path. Docker resolves it only at start, which a probe never does: there
// the old container is already gone when the failure shows.
func TestConformanceBadDevicePath(t *testing.T) {
	s := newProbeStack(t, "device")
	s.change(t, `image = "docker.io/library/busybox:1.36"; devices { new Device { hostPath = "/dev/dill-absent" } }`)
	if s.engine == "podman" {
		if out := s.refused(t); !strings.Contains(out, `service "app": the engine rejected devices[0]`) {
			t.Fatalf("want the service and field: %s", out)
		}
		return
	}
	out, err := exec.Command(s.bin, "-f", s.cfg, "--timeout", testTimeout(), "up").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "/dev/dill-absent") {
		t.Fatalf("want a start failure, got %v: %s", err, out)
	}
	if got := runEngine(t, s.engine, "ps", "-aq", "--filter", "name="+s.stack+"_app"); got != "" {
		t.Fatalf("app container = %q; Docker now rejects the device before removal, update the docs", got)
	}
	if got := s.probes(t); got != "" {
		t.Fatalf("probes left behind: %s", got)
	}
}

func TestConformancePullFailureStopsNothing(t *testing.T) {
	s := newProbeStack(t, "pull")
	s.change(t, `image = "localhost:1/dill/absent:latest"; pullPolicy = "missing"`)
	s.refused(t)
}

// A crash can leave a probe. plan and ps never show it, and the next up removes
// it together with its anonymous volume.
func TestConformanceLeftoverProbe(t *testing.T) {
	s := newProbeStack(t, "leftover")
	image := volumeImage(t, s.engine)
	volumes := volumeCount(t, s.engine)
	name := fmt.Sprintf("dill-probe-%x", time.Now().UnixNano())
	runEngine(t, s.engine, "create", "--name", name, "--label", "dill.probe="+s.stack, "--network", "none", image)
	t.Cleanup(func() { _ = exec.Command(engineBinaryName(s.engine), "rm", "-f", "-v", name).Run() })

	for _, command := range []string{"plan", "ps"} {
		out, err := exec.Command(s.bin, "-f", s.cfg, command).CombinedOutput()
		if err != nil || strings.Contains(string(out), "dill-probe-") {
			t.Fatalf("%s: %v: %s", command, err, out)
		}
	}
	if got := s.probes(t); got == "" {
		t.Fatal("plan or ps removed the leftover probe")
	}
	runDill(t, true, s.bin, "-f", s.cfg, "--timeout", testTimeout(), "up")
	if got := s.probes(t); got != "" {
		t.Fatalf("probes left behind: %s", got)
	}
	if got := volumeCount(t, s.engine); got != volumes {
		t.Fatalf("volumes = %d, want %d", got, volumes)
	}
}
