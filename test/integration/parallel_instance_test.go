//go:build integration

package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// One source file, two instances. Dill keeps no state file of its own for
// local operations: instance identity is the project name (-p), the engine
// holds the rest, and the only per-instance inputs are the published host
// ports and the directory holding the configuration. The test runs the same
// stack as project A and project B with different ports and working
// directories, then proves the two share no resource and that removing B
// leaves A as it was.
const parallelStack = `amends "@SCHEMA@"
config {
  engine = "@ENGINE@"
  volumes { ["data"] {} }
  services {
    ["vpn"] {
      image = "docker.io/library/busybox:1.36"
      pullPolicy = "missing"
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
      ports { new Port { target = 80; published = read("env:DILL_PARALLEL_PORT").toInt(); hostIp = "127.0.0.1" } }
    }
    ["app"] {
      image = "docker.io/library/busybox:1.36"
      pullPolicy = "missing"
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
      networkOwner = "vpn"
      mounts { new VolumeMount { volume = "data"; target = "/data" } }
    }
  }
}
`

type parallelInstance struct {
	stack, dir, cfg string
	port            int
	xdg             []string // per-instance directories Dill must leave empty
}

func (in parallelInstance) env() []string {
	return append(os.Environ(),
		fmt.Sprintf("DILL_PARALLEL_PORT=%d", in.port),
		"XDG_STATE_HOME="+in.xdg[0], "XDG_CACHE_HOME="+in.xdg[1], "XDG_CONFIG_HOME="+in.xdg[2])
}

func (in parallelInstance) dill(t *testing.T, bin string, args ...string) string {
	t.Helper()
	out, diag, err := in.run(bin, args...)
	if err != nil {
		t.Fatalf("dill %s (%s): %v\n%s", strings.Join(args, " "), in.stack, err, diag)
	}
	return out
}

// run returns stdout, then stdout and stderr together for diagnostics.
func (in parallelInstance) run(bin string, args ...string) (string, string, error) {
	cmd := exec.Command(bin, append([]string{"-f", in.cfg, "-p", in.stack}, args...)...)
	cmd.Env = in.env()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.String(), stdout.String() + stderr.String(), err
}

// parallelInventory is what an instance owns in the engine, by name and ID.
type parallelInventory struct {
	containers map[string]string // name -> ID
	started    map[string]string // name -> StartedAt
	volumes    []string
	network    string // ID
}

func inventory(t *testing.T, engine string, in parallelInstance) parallelInventory {
	t.Helper()
	inv := parallelInventory{containers: map[string]string{}, started: map[string]string{}}
	for _, line := range strings.Fields(runEngine(t, engine, "ps", "-a", "--no-trunc", "--filter", "label=dill.stack="+in.stack, "--format", "{{.Names}}|{{.ID}}")) {
		name, id, _ := strings.Cut(line, "|")
		inv.containers[name] = id
		inv.started[name] = runEngine(t, engine, "inspect", "--format", "{{.State.StartedAt}}", name)
	}
	inv.volumes = []string{in.stack + "_data"}
	for _, v := range inv.volumes {
		runEngine(t, engine, "volume", "inspect", v)
	}
	inv.network = runEngine(t, engine, "network", "inspect", "--format", "{{.Id}}", in.stack)
	return inv
}

func (inv parallelInventory) names() []string {
	var out []string
	for name, id := range inv.containers {
		out = append(out, name, id)
	}
	out = append(out, inv.volumes...)
	out = append(out, inv.network)
	sort.Strings(out)
	return out
}

func TestDillParallelInstanceIsolation(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	suffix := time.Now().UnixNano()
	source := strings.NewReplacer("@SCHEMA@", filepath.ToSlash(filepath.Join(root, "dill.pkl")), "@ENGINE@", env.engine).Replace(parallelStack)

	newInstance := func(label string) parallelInstance {
		in := parallelInstance{stack: fmt.Sprintf("dill-it-%s-par-%s-%d", env.engine, label, suffix), dir: t.TempDir(), port: freeHostPort(t)}
		in.cfg = filepath.Join(in.dir, "compose.pkl")
		if err := os.WriteFile(in.cfg, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			in.xdg = append(in.xdg, t.TempDir())
		}
		return in
	}
	a, b := newInstance("a"), newInstance("b")
	for a.port == b.port {
		b.port = freeHostPort(t)
	}
	for _, in := range []parallelInstance{a, b} {
		in := in
		// Disposable synthetic resources: remove them by label and name.
		t.Cleanup(func() {
			eng := engineBinaryName(env.engine)
			if ids := strings.Fields(runEngineOrEmpty(eng, "ps", "-aq", "--filter", "label=dill.stack="+in.stack)); len(ids) > 0 {
				_ = exec.Command(eng, append([]string{"rm", "-f"}, ids...)...).Run()
			}
			_ = exec.Command(eng, "network", "rm", in.stack).Run()
			_ = exec.Command(eng, "volume", "rm", "-f", in.stack+"_data").Run()
		})
	}

	a.dill(t, bin, "--timeout", testTimeout(), "up")
	invA := inventory(t, env.engine, a)
	b.dill(t, bin, "--timeout", testTimeout(), "up")
	invB := inventory(t, env.engine, b)

	// Disjoint resources, and each instance owns its own full set.
	if len(invA.containers) != 2 || len(invB.containers) != 2 {
		t.Fatalf("containers: A=%v B=%v", invA.containers, invB.containers)
	}
	seen := map[string]bool{}
	for _, n := range invA.names() {
		seen[n] = true
	}
	for _, n := range invB.names() {
		if seen[n] {
			t.Fatalf("instances share %q\nA=%v\nB=%v", n, invA.names(), invB.names())
		}
	}
	for name := range invB.containers {
		if !strings.HasPrefix(name, b.stack+"_") {
			t.Fatalf("B container %q is not named for project B", name)
		}
	}
	// Different host ports.
	for _, in := range []parallelInstance{a, b} {
		got := runEngine(t, env.engine, "port", in.stack+"_vpn", "80/tcp")
		if !strings.Contains(got, fmt.Sprintf("127.0.0.1:%d", in.port)) {
			t.Fatalf("%s published %q, want port %d", in.stack, got, in.port)
		}
	}
	// Separate data: a marker written through A is not visible to B.
	runEngine(t, env.engine, "exec", a.stack+"_app", "sh", "-c", "echo A > /data/marker")
	if out, err := runEngineRaw(t, env.engine, "exec", b.stack+"_app", "cat", "/data/marker"); err == nil {
		t.Fatalf("B sees A's data: %q", out)
	}

	// B's plan covers B only, and neither instance sees changes in the other.
	for _, in := range []parallelInstance{a, b} {
		out := in.dill(t, bin, "plan", "--format", "json")
		other := a.stack
		if in.stack == a.stack {
			other = b.stack
		}
		if strings.Contains(out, other) {
			t.Fatalf("plan of %s names the other instance:\n%s", in.stack, out)
		}
		var p planOutput
		if err := json.Unmarshal([]byte(out), &p); err != nil || p.Summary.Create+p.Summary.Recreate+p.Summary.Remove != 0 || p.Summary.Noop == 0 {
			t.Fatalf("plan of %s is not an unchanged stack: %v\n%s", in.stack, err, out)
		}
	}

	// Removing B leaves A as it was.
	// down removes B's containers and, by design, retains the stack network
	// (Docker and Podman cannot remove it identity-safely) and the volume.
	_, down, err := b.run(bin, "--timeout", testTimeout(), "down")
	if err == nil || !strings.Contains(down, "retained") {
		t.Fatalf("B's down: want the retained-network error, got %v\n%s", err, down)
	}
	if strings.Contains(down, a.stack) {
		t.Fatalf("B's down names A:\n%s", down)
	}
	if names := stackContainerNames(t, env.engine, b.stack); names != "" {
		t.Fatalf("B containers remain: %s", names)
	}
	after := inventory(t, env.engine, a)
	if !reflect.DeepEqual(after, invA) {
		t.Fatalf("A changed while B was removed:\nbefore=%+v\nafter=%+v", invA, after)
	}
	for name := range after.containers {
		if state := containerState(t, env.engine, name); state != "running" {
			t.Fatalf("A container %s is %s", name, state)
		}
	}
	if got := runEngine(t, env.engine, "exec", a.stack+"_app", "cat", "/data/marker"); got != "A" {
		t.Fatalf("A's data changed: %q", got)
	}
	var p planOutput
	out := a.dill(t, bin, "plan", "--format", "json")
	if err := json.Unmarshal([]byte(out), &p); err != nil || p.Summary.Create+p.Summary.Recreate+p.Summary.Remove != 0 || p.Summary.Noop == 0 {
		t.Fatalf("A's plan after B's removal: %v\n%s", err, out)
	}

	// Dill wrote nothing of its own: the per-instance state, cache and config
	// directories are empty and each configuration directory holds only its
	// source, so there is no state, lock or journal file to share.
	for _, in := range []parallelInstance{a, b} {
		for _, dir := range in.xdg {
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatalf("%s: Dill wrote into %s: %v %v", in.stack, dir, entries, err)
			}
		}
		if entries, err := os.ReadDir(in.dir); err != nil || len(entries) != 1 || entries[0].Name() != "compose.pkl" {
			t.Fatalf("%s: unexpected files beside the configuration: %v %v", in.stack, entries, err)
		}
	}
}

func runEngineOrEmpty(eng string, args ...string) string {
	out, _ := exec.Command(eng, args...).Output()
	return string(out)
}
