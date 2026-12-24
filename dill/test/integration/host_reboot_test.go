//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// rebooting is an engine in a container of its own, which can be restarted.
// dill/scripts/qualify-reboot.sh starts it.
type rebooting struct {
	*moveSide
	outer string
}

func newRebooting(t *testing.T, ctx context.Context) *rebooting {
	t.Helper()
	kind, socket, _ := strings.Cut(os.Getenv("DILL_TEST_REBOOT"), " ")
	r := &rebooting{moveSide: &moveSide{t: t, kind: kind, socket: socket}, outer: os.Getenv("DILL_TEST_REBOOT_OUTER")}
	if socket == "" || r.outer == "" {
		t.Skip("run dill/scripts/qualify-reboot.sh")
	}
	r.answers()
	r.run("load", "-i", os.Getenv("DILL_TEST_REBOOT_IMAGE"))
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Fatal("pinned Pkl required")
	}
	state := t.TempDir()
	if err := os.Chmod(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if r.h, err = host.Open(ctx, host.Options{Engine: host.EngineKind(kind), Socket: socket, StateDir: state, SecretsDir: "/run/dill/secrets", PklPath: pkl, PklCacheDir: t.TempDir()}); err != nil {
		t.Fatal(err, failureDetail(err))
	}
	t.Cleanup(func() { r.h.Close() })
	return r
}

// inside runs a script on the machine whose engine it is.
func (r *rebooting) inside(script string) string {
	r.t.Helper()
	out, err := exec.Command("docker", "--host", "unix:///var/run/docker.sock", "exec", r.outer, "sh", "-ec", script).CombinedOutput()
	if err != nil {
		r.t.Fatalf("%s: %v\n%s", script, err, out)
	}
	return strings.TrimSpace(string(out))
}

// answers waits until the engine does, and lets the test's user at its socket.
func (r *rebooting) answers() {
	r.t.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
		_, _ = exec.Command("docker", "--host", "unix:///var/run/docker.sock", "exec", r.outer, "chmod", "666", strings.TrimPrefix(r.socket, "unix://")).CombinedOutput()
		out, err := r.try("ps")
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatal(out)
		}
	}
}

// reboot restarts the machine. What was mounted is not there afterwards. A
// Podman's containers are started by its own boot unit, here without systemd.
func (r *rebooting) reboot() {
	r.t.Helper()
	if out, err := exec.Command("docker", "--host", "unix:///var/run/docker.sock", "restart", r.outer).CombinedOutput(); err != nil {
		r.t.Fatal(string(out))
	}
	r.answers()
	if r.kind == "podman" {
		r.inside(`$(sed -n 's/^ExecStart=//p' /usr/lib/systemd/system/podman-restart.service | sed 's/\$LOGGING//') || true`)
	}
}

func (r *rebooting) state(container string) string {
	r.t.Helper()
	return r.run("inspect", "--format", "{{.State.Status}}", container)
}

// eventually waits for a container's state: Docker starts them in parallel.
func (r *rebooting) eventually(container, want string) {
	r.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); r.state(container) != want; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			r.t.Fatalf("%s is %s, not %s", container, r.state(container), want)
		}
	}
}

// Storage that is late after a reboot holds back what needs it, and only that,
// until a start finds it there.
func TestHostRebootWithLateStorage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	r := newRebooting(t, ctx)
	const stack = "late"
	// The volume is on the storage too, as one of an NFS export is. Podman reads
	// such a volume only while it is mounted, so it gets a folder there.
	attach := func() {
		r.inside("mkdir -p /mnt/nas && mount -t tmpfs tmpfs /mnt/nas && mkdir -p /mnt/nas/app /mnt/nas/volume && printf nas > /mnt/nas/app/.dill-storage && printf vol > /mnt/nas/volume/which")
	}
	attach()
	volumes, files := "", `new BindMount { source = "/mnt/nas/volume"; target = "/data"; expect = new StorageMarker { id = "vol"; file = "which" } }`
	if r.kind == "docker" {
		r.run("volume", "create", "-o", "type=none", "-o", "o=bind", "-o", "device=/mnt/nas/volume", "late_files")
		volumes = `volumes { ["files"] { ownership = "external"; name = "late_files"; expect = new StorageMarker { id = "vol"; file = "which" } } }`
		files = `new VolumeMount { volume = "files"; target = "/data" }`
	}
	root := t.TempDir()
	schema, err := os.ReadFile(filepath.Join(repoRoot(t), "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	service := func(more string) string {
		return `{ image = "docker.io/library/busybox:1.36"; command = List("sh", "-c", "trap exit TERM; while :; do sleep 1; done"); ` + more + ` }`
	}
	recipe := `amends "dill.pkl"
config {
  engine = "` + r.kind + `"
  ` + volumes + `
  services {
    ["db"] ` + service(`restart = "always"; mounts { new BindMount { source = "/mnt/nas/app"; target = "/data"; expect = new StorageMarker { id = "nas" } } }`) + `
    ["files"] ` + service(`restart = "unless-stopped"; mounts { `+files+` }`) + `
    ["web"] ` + service(`restart = "always"; dependsOn { new { service = "db" } }`) + `
    ["other"] ` + service(`restart = "always"`) + `
  }
}`
	if err := errors.Join(os.WriteFile(filepath.Join(root, "dill.pkl"), schema, 0o600), os.WriteFile(filepath.Join(root, "main.pkl"), []byte(recipe), 0o600)); err != nil {
		t.Fatal(err)
	}
	n := 0
	apply := func(action host.Action) (host.Result, host.Plan, error) {
		t.Helper()
		request := host.Request{Action: action, Stack: stack, Recipe: &host.Recipe{Root: root, Entrypoint: "main.pkl"}, Timeout: 30 * time.Second}
		plan, err := r.h.Plan(ctx, request)
		if err != nil {
			t.Fatal(action, err, failureDetail(err))
		}
		n++
		result, err := r.h.Apply(ctx, host.ApplyRequest{Request: request, RequestID: fmt.Sprintf("%032x", n), Digest: plan.Digest}, nil)
		return result, plan, err
	}
	succeeds := func(action host.Action) host.Plan {
		t.Helper()
		result, plan, err := apply(action)
		if err != nil || result.Outcome != host.OutcomeSucceeded {
			t.Fatal(action, err, failureDetail(err), result)
		}
		return plan
	}
	declines := func(action host.Action) {
		t.Helper()
		result, _, err := apply(action)
		var failure *host.Error
		if result.Outcome != host.OutcomeDeclined || !errors.As(err, &failure) || failure.Reason != host.ReasonCheckFailed || len(failure.Checks) == 0 || failure.Checks[0].ID != host.CheckStorage {
			t.Fatal(action, err, failureDetail(err), result)
		}
	}
	storage := func(present bool, waiting ...string) {
		t.Helper()
		all, err := r.h.Storage(ctx, stack)
		found := all.Held
		if err != nil || len(found) != 2 {
			t.Fatal(err, all)
		}
		if slices.Sort(all.Waiting); !slices.Equal(all.Waiting, waiting) {
			t.Errorf("%v wait, not %v", all.Waiting, waiting)
		}
		for _, f := range found {
			if (f.State == host.StoragePresent) != present {
				t.Errorf("storage of %v is %s, there: %v", f.Services, f.State, present)
			}
		}
		if !slices.Equal(found[0].Services, []string{"db", "web"}) || !slices.Equal(found[1].Services, []string{"files"}) {
			t.Error("held", found)
		}
		if left := r.run("ps", "-aq", "--filter", "label="+orchestrator.ProbeLabel); left != "" {
			t.Error("containers left:", left)
		}
	}

	plan := succeeds(host.Up)
	// Podman 5.4 leaves unless-stopped down at boot, and says so.
	leaves := slices.ContainsFunc(plan.Checks, func(c host.Check) bool { return c.ID == host.CheckBoot })
	if old := strings.Contains(r.run("version", "--format", "{{.Server.Version}}"), "5.4."); leaves != old {
		t.Errorf("the plan warns: %v, an old Podman: %v", leaves, old)
	}
	if again, err := r.h.Plan(ctx, host.Request{Action: host.Up, Stack: stack, Recipe: &host.Recipe{Root: root, Entrypoint: "main.pkl"}}); err != nil ||
		slices.ContainsFunc(again.Changes, func(c host.Change) bool { return c.Verb != host.VerbNone }) {
		t.Fatal("the marker files are a difference:", err, again.Changes)
	}
	storage(true)
	// Nothing of the storage itself reaches a service that only depends on it.
	if seen := r.run("exec", stack+"_web", "sh", "-c", "cat /.dill/storage/*; ls /data 2>&1 || true"); !strings.HasPrefix(seen, "nas") || !strings.Contains(seen, "No such file") {
		t.Error("web sees", seen)
	}

	r.reboot()
	r.eventually(stack+"_other", "running")
	for _, name := range []string{"db", "web", "files"} {
		if state := r.state(stack + "_" + name); state == "running" {
			t.Errorf("%s runs without its storage", name)
		}
	}
	// What the engine did not try to start, nothing held back.
	waiting := []string{"db", "files", "web"}
	if leaves {
		waiting = []string{"db", "web"}
	}
	storage(false, waiting...)
	declines(host.Start)
	if state := r.state(stack + "_other"); state != "running" {
		t.Error("a declined start left other", state)
	}

	attach()
	storage(true, waiting...)
	time.Sleep(3 * time.Second)
	if state := r.state(stack + "_db"); state == "running" {
		t.Error("the engine started db by itself; then nothing has to")
	}
	// The right file with another ID is not the right storage.
	r.inside("printf other > /mnt/nas/app/.dill-storage")
	declines(host.Start)
	r.inside("printf nas > /mnt/nas/app/.dill-storage")
	succeeds(host.Start)
	started := map[string]string{}
	for _, name := range []string{"db", "web", "files", "other"} {
		if state := r.state(stack + "_" + name); state != "running" {
			t.Errorf("%s is %s", name, state)
		}
		started[name] = r.run("inspect", "--format", "{{.State.StartedAt}}", stack+"_"+name)
	}
	storage(true)
	if started["web"] < started["db"] {
		t.Error("web started before db:", started)
	}

	// A restart without the storage would leave down what runs.
	r.run("stop", "-t", "1", stack+"_other")
	storage(true) // stopped by hand, so not waiting
	r.run("start", stack+"_other")
	started["other"] = r.run("inspect", "--format", "{{.State.StartedAt}}", stack+"_other")
	r.inside("umount -l /mnt/nas")
	declines(host.Restart)
	for name, at := range started {
		if now := r.run("inspect", "--format", "{{.State.StartedAt}} {{.State.Status}}", stack+"_"+name); now != at+" running" {
			t.Errorf("%s was touched: %s, was %s", name, now, at)
		}
	}
}
