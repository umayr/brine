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
	s.write(t, app, "", "")
}

func (s probeStack) write(t *testing.T, app, dep, top string) {
	t.Helper()
	body := fmt.Sprintf(`amends %q
name = %q
engine = %q
%s
services {
  ["dep"] {
    image = "docker.io/library/busybox:1.36"
    restart = "no"; stopGracePeriod = 1.s; command { "sleep"; "300" }
    %s
  }
  ["app"] {
    stopGracePeriod = 1.s; command = new Listing { "sleep"; "300" }
    dependsOn { ["dep"] {} }
    %s
  }
}
`, filepath.ToSlash(filepath.Join(s.root, "dill.pkl")), s.stack, s.engine, top, dep, app)
	if err := os.WriteFile(s.cfg, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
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

// refused runs an `up` that must fail and leave the engine's containers,
// networks, volumes and images as they were, and returns its output.
func (s probeStack) refused(t *testing.T) string {
	t.Helper()
	before := engineSnapshot(t, s.engine)
	out, err := exec.Command(s.bin, "-f", s.cfg, "--timeout", testTimeout(), "up").CombinedOutput()
	if err == nil {
		t.Fatalf("up succeeded: %s", out)
	}
	if after := engineSnapshot(t, s.engine); after != before {
		t.Fatalf("up changed the engine\nbefore:\n%s\nafter:\n%s\n%s", before, after, out)
	}
	if got := s.probes(t); got != "" {
		t.Fatalf("probes left behind: %s", got)
	}
	return string(out)
}

func TestConformanceMissingBindSourceStopsBeforeDisruption(t *testing.T) {
	s := newProbeStack(t, "bind")
	source := filepath.Join(s.dir, "absent")
	image := volumeImage(t, s.engine)
	// The change also needs a new network, which a refused up must not create.
	s.write(t, fmt.Sprintf(`image = %q; pullPolicy = "never"; mounts { ["/data"] { bind = %q } }; networks { ["newnet"] {} }`, image, source),
		"", `networks { ["newnet"] {} }`)
	out := s.refused(t)
	if !strings.Contains(out, "the engine rejected mounts[") || !strings.Contains(out, "app") || strings.Contains(out, source) {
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
	runEngine(t, s.engine, "network", "rm", s.stack+"_newnet")
}

// A probe neither creates a missing named volume nor fills an empty one from
// the image, whether it is accepted or rejected.
func TestConformanceProbeLeavesVolumesAlone(t *testing.T) {
	s := newProbeStack(t, "volumes")
	kept := s.stack + "_kept"
	runEngine(t, s.engine, "volume", "create", "--label", "dill.managed=true", "--label", "dill.stack="+s.stack, kept)
	t.Cleanup(func() {
		_ = exec.Command(engineBinaryName(s.engine), "volume", "rm", "-f", kept, s.stack+"_fresh").Run()
	})
	empty := func() {
		t.Helper()
		if got := runEngine(t, s.engine, "run", "--rm", "--network", "none", "-v", kept+":/probe-check", "docker.io/library/busybox:1.36", "ls", "-A", "/probe-check"); got != "" {
			t.Fatalf("the probe filled the volume: %s", got)
		}
	}
	const volumes = `volumes { ["kept"] {}; ["fresh"] {} }`
	// /etc has content in the image, which a create would copy into an empty volume.
	const mounts = `["/etc"] { volume = "kept" }; ["/fresh"] { volume = "fresh"; readOnly = true }`
	const image = `image = "docker.io/library/busybox:1.36"; `
	bad := fmt.Sprintf(`["/absent"] { bind = %q }`, filepath.Join(s.dir, "absent"))

	// app is probed successfully, then dep is rejected.
	s.write(t, image+"mounts { "+mounts+" }", "mounts { "+bad+" }", volumes)
	if out := s.refused(t); !strings.Contains(out, `service \"dep\"`) {
		t.Fatalf("want dep rejected: %s", out)
	}
	empty()

	// app's own probe is rejected.
	s.write(t, image+"mounts { "+mounts+"; "+bad+" }", "", volumes)
	if out := s.refused(t); !strings.Contains(out, `service \"app\"`) {
		t.Fatalf("want app rejected: %s", out)
	}
	empty()

	// The same volumes apply once nothing is wrong.
	s.write(t, image+"mounts { "+mounts+" }", "", volumes)
	runDill(t, true, s.bin, "-f", s.cfg, "--timeout", testTimeout(), "up")
}

// Docker looks for a device at a start only and both engines for a GPU, so a
// probe goes that far: the old container runs on when there is none.
func TestConformanceMissingDeviceStopsNothing(t *testing.T) {
	s := newProbeStack(t, "device")
	const image = `image = "docker.io/library/busybox:1.36"; `
	s.change(t, image+`devices { new { hostPath = "/dev/dill-absent" } }`)
	if out := s.refused(t); !strings.Contains(out, "the engine rejected devices[0].hostPath") || !strings.Contains(out, "nothing was stopped") {
		t.Fatalf("want the device named: %s", out)
	}

	if found, _ := filepath.Glob("/dev/nvidia*"); len(found) > 0 {
		t.Skip("this machine has a GPU")
	}
	for _, gpus := range []string{`gpus = "all"`, `gpus = 1`, `gpus { "0" }`} {
		s.change(t, image+gpus)
		if out := s.refused(t); !strings.Contains(out, "cannot give it the GPUs it asks for: ") || !strings.Contains(out, "nothing was stopped") {
			t.Fatalf("%s: want the reason: %s", gpus, out)
		}
	}
}

// Only a start shows that a limit may not be raised: more open files than
// any kernel can be set to allow, or inside an LXC any more than that has.
func TestConformanceUlimitTooHighStopsNothing(t *testing.T) {
	s := newProbeStack(t, "ulimit")
	s.change(t, `image = "docker.io/library/busybox:1.36"; ulimits { ["nofile"] = 2147483647 }`)
	if out := s.refused(t); !strings.Contains(out, "the engine rejected ulimits (the host does not let it raise them so far); nothing was stopped") {
		t.Fatalf("want the limits named: %s", out)
	}
}

// A device reaches the container under its name, stays unchanged for plan and
// is replaced when the recipe changes. Rootless Docker cannot rename one.
func TestConformanceDevices(t *testing.T) {
	s := newProbeStack(t, "devices")
	const image = `image = "docker.io/library/busybox:1.36"; `
	apply := func(devices, present, absent string) {
		t.Helper()
		s.change(t, image+devices)
		if out := runDill(t, false, s.bin, "-f", s.cfg, "plan"); !strings.Contains(out, "1 to recreate") {
			t.Fatalf("plan: %s", out)
		}
		runDill(t, true, s.bin, "-f", s.cfg, "--timeout", testTimeout(), "up")
		runEngine(t, s.engine, "exec", s.stack+"_app", "sh", "-c", "test -c "+present+" && test ! -e "+absent)
		if out := runDill(t, true, s.bin, "-f", s.cfg, "plan"); !strings.Contains(out, "0 to recreate") {
			t.Fatalf("plan after up: %s", out)
		}
	}
	apply(`devices { new { hostPath = "/dev/fuse"; containerPath = "/dev/one" }; new { hostPath = "/dev/net/tun" } }`, "/dev/one -a -c /dev/net/tun", "/dev/two")
	apply(`devices { new { hostPath = "/dev/fuse"; containerPath = "/dev/two"; permissions = "rw" } }`, "/dev/two", "/dev/one")

	// Only a rootful engine holds a container to less.
	s.change(t, image+`devices { new { hostPath = "/dev/fuse"; containerPath = "/dev/two"; permissions = "r" } }`)
	if s.engine == "podman" && runEngine(t, s.engine, "info", "--format", "{{.Host.Security.Rootless}}") == "true" {
		if out := s.refused(t); !strings.Contains(out, "rootless Podman cannot limit the device /dev/fuse") {
			t.Fatalf("want the limit: %s", out)
		}
		return
	}
	runDill(t, true, s.bin, "-f", s.cfg, "--timeout", testTimeout(), "up")
	runEngine(t, s.engine, "exec", s.stack+"_app", "sh", "-c", ": < /dev/two && ! (: <> /dev/two) 2>/dev/null")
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
