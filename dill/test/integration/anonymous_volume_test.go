//go:build integration

package integration

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// The data a service keeps in a volume its image declares, and its recipe does
// not, stays with the service whatever replaces its container.
func TestAnonymousVolumesSurviveRecreation(t *testing.T) {
	env := integrationEnv(t)
	repo := repoRoot(t)
	bin := dillBinary(t, repo)
	stack := fmt.Sprintf("dill-it-anon-%d", time.Now().UnixNano())
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join(repo, "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dill.pkl"), schema, 0o600); err != nil {
		t.Fatal(err)
	}
	image := "localhost/dill-it-volume:" + stack
	if err := os.WriteFile(filepath.Join(root, "Dockerfile"), []byte("FROM docker.io/library/busybox:1.36\nVOLUME /data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runEngine(t, env.engine, "build", "-t", image, root)
	t.Cleanup(func() { _, _ = runEngineRaw(t, env.engine, "rmi", "-f", image) })
	volumes := func() []string { return strings.Fields(runEngine(t, env.engine, "volume", "ls", "-q")) }
	before := volumes()
	t.Cleanup(func() {
		for _, name := range volumes() {
			if !slices.Contains(before, name) {
				_, _ = runEngineRaw(t, env.engine, "volume", "rm", name)
			}
		}
	})

	type recipe struct{ value, port, health, owner, mount, job, old string }
	write := func(r recipe) string {
		db := fmt.Sprintf(`image = %q; pullPolicy = "never"; command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done"); environment { ["K"] = %q }`, image, r.value)
		if r.port != "" {
			db += fmt.Sprintf(`; ports { new { published = %s; target = 80 } }`, r.port)
		}
		if r.health != "" {
			db += fmt.Sprintf(`; healthcheck { test = new ExecTest { argv { %q } }; interval = 1.s; retries = 1 }`, r.health)
		}
		extra, declared := "", ""
		if r.mount != "" {
			db += `; mounts { new VolumeMount { volume = "kept"; target = "/data" } }`
			declared = `volumes { ["kept"] {} }`
		}
		if r.old != "" {
			db += `; mounts { new VolumeMount { volume = "old"; target = "/data" } }`
			declared = fmt.Sprintf(`volumes { ["old"] { ownership = "external"; name = %q } }`, r.old)
		}
		if r.owner != "" {
			db += `; networkOwner = "vpn"`
			command := `"sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done"`
			if r.owner == "broken" {
				command = `"/nonexistent"`
			}
			extra = fmt.Sprintf(`["vpn"] { image = "docker.io/library/busybox:1.36"; command = List(%s); environment { ["K"] = %q } }`, command, r.owner)
		}
		jobs := ""
		if r.job != "" {
			jobs = fmt.Sprintf(`jobs { ["init"] { image = %q; pullPolicy = "never"; command = List("true") } }`, image)
		}
		body := fmt.Sprintf("amends \"dill.pkl\"\nconfig { name = %q; engine = %q\n%s\n%s\nservices {\n[\"db\"] { %s }\n%s\n} }\n",
			stack, env.engine, declared, jobs, db, extra)
		path := filepath.Join(root, "main.pkl")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	run := func(r recipe, args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, bin, append([]string{"-f", write(r)}, args...)...).CombinedOutput()
		return string(out), err
	}
	up := func(r recipe, args ...string) string {
		t.Helper()
		out, err := run(r, append([]string{"up"}, args...)...)
		if err != nil {
			t.Fatal(err, out)
		}
		return out
	}
	fails := func(r recipe, want ...string) {
		t.Helper()
		out, err := run(r, "up", "--timeout", "30s")
		if err == nil {
			t.Fatal("must fail", out)
		}
		for _, text := range want {
			if !strings.Contains(out, text) {
				t.Fatalf("missing %q in %s", text, out)
			}
		}
	}
	db := stack + "_db"
	id := func() string { return runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", db) }
	holds := func(when string) {
		t.Helper()
		if got, err := runEngineRaw(t, env.engine, "exec", db, "cat", "/data/marker"); err != nil || got != "kept" {
			t.Fatal(when, ": data lost", got, err)
		}
	}
	cleanupStack(t, bin, "", stack)

	base := recipe{value: "one"}
	up(base)
	runEngine(t, env.engine, "exec", db, "sh", "-c", "echo kept > /data/marker")

	// A recreate, and another of the container that carried it.
	old := id()
	if out := up(base, "--force-recreate"); !strings.Contains(out, "carrying data volume") || id() == old {
		t.Fatal(out)
	}
	holds("first recreate")
	changed := recipe{value: "two"}
	if out, _ := run(changed, "plan"); !strings.Contains(out, "keeps data volume") {
		t.Fatal(out)
	}
	hostKeeps(t, ctx, env.engine, root, write(changed), stack, db)
	up(changed)
	holds("second recreate")
	// Carrying changes nothing about what is compared.
	old = id()
	up(changed)
	if out, err := run(changed, "plan"); err != nil || id() != old || strings.Contains(out, "recreated") {
		t.Fatal(err, out)
	}

	// The new container does not start: its port is taken.
	listener := runEngine(t, env.engine, "run", "-d", "--stop-timeout", "1", "-p", "80", "docker.io/library/busybox:1.36", "sleep", "300")
	t.Cleanup(func() { _, _ = runEngineRaw(t, env.engine, "rm", "-f", listener) })
	address := strings.Split(runEngine(t, env.engine, "port", listener, "80"), "\n")[0]
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(address, err)
	}
	taken := recipe{value: "two", port: port}
	fails(taken, "kept because it holds data")
	runEngine(t, env.engine, "inspect", db)
	runEngine(t, env.engine, "stop", "-t", "0", listener)
	up(taken) // the same recipe
	holds("start after a failed start")

	runEngine(t, env.engine, "rm", "-f", db) // frees the port again; keeps the volume on both engines
	up(base)
	// Removing a container by hand lets go of its data, so write it again.
	runEngine(t, env.engine, "exec", db, "sh", "-c", "echo kept > /data/marker")
	runEngine(t, env.engine, "start", listener)
	_, port, err = net.SplitHostPort(strings.Split(runEngine(t, env.engine, "port", listener, "80"), "\n")[0])
	if err != nil {
		t.Fatal(err)
	}
	fails(recipe{value: "two", port: port}, "kept because it holds data")
	up(changed) // a changed recipe
	holds("recreate after a failed start")

	// The new container starts and is unhealthy: the teardown keeps it.
	fails(recipe{value: "two", health: "false"}, "kept because it holds data")
	runEngine(t, env.engine, "inspect", db)
	up(changed)
	holds("recreate after a failed health check")

	// A consumer is removed before its network owner is replaced.
	up(recipe{value: "two", owner: "one"})
	holds("moved onto an owner")
	old = id()
	up(recipe{value: "two", owner: "two"})
	if id() == old {
		t.Fatal("consumer was not replaced")
	}
	holds("recreated network owner")

	// Its consumers are gone before a replacement owner starts. If that fails,
	// the error says where their data is.
	fails(recipe{value: "two", owner: "broken"}, "data volume", "is not attached to any container")
	up(recipe{value: "two", owner: "two"})
	runEngine(t, env.engine, "exec", db, "sh", "-c", "echo kept > /data/marker")
	up(changed)
	holds("left the owner")

	// Docker before 23 did not label the volumes it named, and still does not.
	if env.engine == "docker" {
		old := fmt.Sprintf("%064x", time.Now().UnixNano())
		runEngine(t, env.engine, "volume", "create", old)
		runEngine(t, env.engine, "run", "--rm", "-v", old+":/data", image, "sh", "-c", "echo old > /data/marker")
		// Gets it mounted in the service's container, then forgets it.
		up(recipe{value: "two", old: old})
		up(changed, "--force-recreate")
		if got := runEngine(t, env.engine, "exec", db, "cat", "/data/marker"); got != "old" {
			t.Fatal("unlabelled volume not carried", got)
		}
		runEngine(t, env.engine, "exec", db, "sh", "-c", "echo kept > /data/marker")
	}

	// Jobs leave nothing behind, and a declared volume takes the path over.
	count := len(volumes())
	job := recipe{value: "two", job: "yes"}
	for range 2 {
		if out, err := run(job, "job", "init"); err != nil {
			t.Fatal(err, out)
		}
	}
	// The network is retained on purpose, which down reports as a failure.
	_, _ = run(job, "down")
	if len(volumes()) != count {
		t.Fatal("job volumes left behind", volumes())
	}
	// Down and up starts empty, as documented.
	up(base)
	if got, err := runEngineRaw(t, env.engine, "exec", db, "cat", "/data/marker"); err == nil {
		t.Fatal("data came back after down", got)
	}
	up(recipe{value: "one", mount: "yes"})
	if out := runEngine(t, env.engine, "inspect", "--format", "{{range .Mounts}}{{.Name}}{{end}}", db); out != stack+"_kept" {
		t.Fatal("declared volume not mounted", out)
	}
}

// host.Plan says which volume a recreate keeps.
func hostKeeps(t *testing.T, ctx context.Context, engine, root, recipe, stack, container string) {
	t.Helper()
	socket := hostSocket(engine)
	if !strings.HasPrefix(socket, "unix:///") {
		return
	}
	pkl := os.Getenv("DILL_PKL_PATH")
	if pkl == "" {
		var err error
		if pkl, err = exec.LookPath("pkl"); err != nil {
			t.Fatal("pinned Pkl required")
		}
	}
	pkl, err := filepath.Abs(pkl)
	if err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	if err := os.Chmod(state, 0o700); err != nil {
		t.Fatal(err)
	}
	h, err := host.Open(ctx, host.Options{Engine: host.EngineKind(engine), Socket: socket, StateDir: state,
		SecretsDir: "/run/dill/secrets", PklPath: pkl, PklCacheDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	forgetMarker(t, engine, state)
	defer h.Close()
	plan, err := h.Plan(ctx, host.Request{Action: host.Up, Stack: stack, Recipe: &host.Recipe{Root: root, Entrypoint: filepath.Base(recipe)}})
	if err != nil {
		t.Fatal(err)
	}
	mounted := runEngine(t, engine, "inspect", "--format", "{{range .Mounts}}{{.Name}}{{end}}", container)
	for _, change := range plan.Changes {
		if change.Resource.Kind == host.Volume && change.Verb == host.VerbKeep && change.Resource.Name == mounted {
			return
		}
	}
	t.Fatal("kept volume not listed", plan.Changes)
}
