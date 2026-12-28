//go:build integration

package integration

import (
	"bytes"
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

type planOutput struct {
	Summary struct {
		Create   int `json:"create"`
		Recreate int `json:"recreate"`
		Remove   int `json:"remove"`
		Noop     int `json:"noop"`
	} `json:"summary"`
}

type statusOutput struct {
	Stack      string `json:"stack"`
	Engine     string `json:"engine"`
	Services   int    `json:"services"`
	Containers []struct {
		Name  string `json:"name"`
		State string `json:"state"`
	} `json:"containers"`
}

type stackOutput struct {
	Name       string `json:"name"`
	Engine     string `json:"engine"`
	Containers int    `json:"containers"`
}

func TestDillRealEngineLifecycle(t *testing.T) {
	env := integrationEnv(t)

	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-it-%s-%d", env.engine, time.Now().UnixNano())
	cfg := filepath.Join(t.TempDir(), "compose.pkl")

	writeConfig(t, cfg, root, env.engine, stack, "one")
	cleanupStack(t, bin, cfg, stack)

	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	runDill(t, true, bin, "-f", cfg, "--timeout", "30s", "wait", "app")
	assertStatus(t, bin, cfg, stack, env.engine, "running")
	assertStacks(t, bin, env.engine, stack)
	assertExecOutput(t, bin, cfg, "one\n")
	assertNoopPlan(t, bin, cfg, 1)
	assertNoopDiff(t, bin, cfg, 1)

	runDill(t, true, bin, "-f", cfg, "stop", "app")
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "start", "--no-deps", "app")
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "wait", "app")
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "restart", "--no-deps", "app")
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "wait", "app")

	writeConfig(t, cfg, root, env.engine, stack, "two")
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	assertExecOutput(t, bin, cfg, "two\n")
	assertNoopPlan(t, bin, cfg, 1)

	runDill(t, true, bin, "-f", cfg, "stop", "app")
	runDill(t, true, bin, "-f", cfg, "rm", "--yes", "app")
	assertMissingConfiguredService(t, bin, cfg)
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up", "--pull", "missing", "--no-deps", "app")

	runDillDown(t, env.engine, stack, bin, "-f", cfg, "down")
	assertEmptyStack(t, bin, cfg)
}

func TestDillRealEngineDataPlaneCommands(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-it-%s-data-%d", env.engine, time.Now().UnixNano())
	cfg := filepath.Join(t.TempDir(), "compose.pkl")

	writeDataPlaneConfig(t, cfg, root, env.engine, stack)
	cleanupStack(t, bin, cfg, stack)

	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	// The fixture publishes host port 0; the engine's allocated port must
	// converge rather than cause a recreation on every subsequent plan.
	assertNoopPlan(t, bin, cfg, 1)

	logs := runDill(t, true, bin, "-f", cfg, "logs", "--tail", "2", "app")
	if !strings.Contains(logs, "alpha") || !strings.Contains(logs, "beta") {
		t.Fatalf("logs output missing expected lines: %q", logs)
	}

	port := runDill(t, true, bin, "-f", cfg, "port", "app", "8080")
	if !strings.Contains(port, "8080/tcp") {
		t.Fatalf("port output = %q, want published 8080/tcp", port)
	}
	portJSON := runDill(t, true, bin, "-f", cfg, "port", "--format", "json", "app")
	var ports []string
	if err := json.Unmarshal([]byte(portJSON), &ports); err != nil {
		t.Fatalf("parsing port JSON: %v\n%s", err, portJSON)
	}
	if len(ports) == 0 {
		t.Fatalf("expected published ports, got %s", portJSON)
	}

	top := runDill(t, true, bin, "-f", cfg, "top", "app")
	if !strings.Contains(strings.ToLower(top), "pid") {
		t.Fatalf("top output missing PID header: %q", top)
	}

	hostIn := filepath.Join(t.TempDir(), "in.txt")
	if err := os.WriteFile(hostIn, []byte("copied\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runDill(t, true, bin, "-f", cfg, "cp", hostIn, "app:/tmp/in.txt")
	assertExecOutputCommand(t, bin, cfg, []string{"cat", "/tmp/in.txt"}, "copied\n")

	hostOut := filepath.Join(t.TempDir(), "out.txt")
	runDill(t, true, bin, "-f", cfg, "cp", "app:/tmp/in.txt", hostOut)
	got, err := os.ReadFile(hostOut)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "copied\n" {
		t.Fatalf("copied file = %q", got)
	}
}

func TestDillRealEngineTeardown(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-it-%s-teardown-%d", env.engine, time.Now().UnixNano())
	cfg := filepath.Join(t.TempDir(), "compose.pkl")

	writeVolumeConfig(t, cfg, root, env.engine, stack)
	volume := stack + "_" + stack + "-data"
	t.Cleanup(func() { _ = exec.Command(engineBinaryName(env.engine), "volume", "rm", "-f", volume).Run() })
	cleanupStack(t, bin, cfg, stack)

	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	runDill(t, true, bin, "-f", cfg, "teardown", "--yes", "--force")
	if !volumeExists(t, env.engine, volume) {
		t.Fatal("teardown deleted the volume without --delete-volumes")
	}
	assertEmptyStack(t, bin, cfg)

	// A stopped container that mounts it keeps the volume.
	holder := stack + "-holder"
	t.Cleanup(func() { _ = exec.Command(engineBinaryName(env.engine), "rm", "-f", holder).Run() })
	runEngine(t, env.engine, "create", "--name", holder, "-v", volume+":/data", "docker.io/library/busybox:1.36", "true")
	out, err := exec.Command(bin, "-f", cfg, "teardown", "--yes", "--delete-volumes").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "in use by "+holder) || !volumeExists(t, env.engine, volume) {
		t.Fatalf("a volume in use was not kept and reported: err=%v output=%s", err, out)
	}
	runEngine(t, env.engine, "rm", holder)
	runDill(t, true, bin, "-f", cfg, "teardown", "--yes", "--delete-volumes")
	if volumeExists(t, env.engine, volume) {
		t.Fatal("teardown --delete-volumes left the volume")
	}
}

func TestDillImageUpdateRecreates(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-it-%s-image-%d", env.engine, time.Now().UnixNano())
	cfg := filepath.Join(t.TempDir(), "compose.pkl")
	tag := "localhost/dill-it-image:latest"

	// Two distinct images under one tag: moving the tag simulates a registry
	// update without needing a registry.
	runEngine(t, env.engine, "pull", "docker.io/library/busybox:1.36")
	runEngine(t, env.engine, "pull", "docker.io/library/alpine:3.20")
	runEngine(t, env.engine, "tag", "docker.io/library/busybox:1.36", tag)

	// Registered before cleanupStack so it runs after `dill down` (LIFO).
	t.Cleanup(func() {
		_ = exec.Command(engineBinaryName(env.engine), "rmi", "-f", tag).Run()
	})
	writeImageConfig(t, cfg, root, env.engine, stack, tag)
	cleanupStack(t, bin, cfg, stack)

	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	before := runEngine(t, env.engine, "inspect", "--format", "{{.Image}}", stack+"_app")
	assertNoopPlan(t, bin, cfg, 1)

	// Point the tag at a different image, as a tag move would.
	runEngine(t, env.engine, "tag", "docker.io/library/alpine:3.20", tag)

	planOut := runDill(t, false, bin, "-f", cfg, "plan", "--format", "json")
	var p planOutput
	if err := json.Unmarshal([]byte(planOut), &p); err != nil {
		t.Fatalf("parsing plan JSON: %v\n%s", err, planOut)
	}
	if p.Summary.Recreate != 1 {
		t.Fatalf("expected 1 recreate after tag move, got %+v\n%s", p.Summary, planOut)
	}
	if !strings.Contains(planOut, `"image_id"`) {
		t.Fatalf("plan did not report an image_id diff:\n%s", planOut)
	}

	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	after := runEngine(t, env.engine, "inspect", "--format", "{{.Image}}", stack+"_app")
	if before == after {
		t.Fatalf("container image did not change after tag move (still %s)", before)
	}
}

// Podman reports the name it resolved a short reference to: a local tag as
// localhost/…, an image of a registry under that registry's name. Neither is a
// change of the recipe.
func TestDillShortImageNameIsNotRecreated(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-it-%s-short-%d", env.engine, time.Now().UnixNano())
	cfg := filepath.Join(t.TempDir(), "compose.pkl")
	first, second := stack+":1", stack+":2"

	runEngine(t, env.engine, "pull", "docker.io/library/busybox:1.36")
	runEngine(t, env.engine, "pull", "docker.io/library/alpine:3.20")
	_, digest, ok := strings.Cut(runEngine(t, env.engine, "image", "inspect", "--format", "{{index .RepoDigests 0}}", "docker.io/library/alpine:3.20"), "@")
	if !ok {
		t.Fatal("alpine has no digest")
	}
	runEngine(t, env.engine, "tag", "docker.io/library/busybox:1.36", first)
	runEngine(t, env.engine, "tag", "docker.io/library/busybox:1.36", second)
	t.Cleanup(func() {
		_ = exec.Command(engineBinaryName(env.engine), "rmi", "-f", first, second).Run()
	})

	write := func(local string) {
		t.Helper()
		body := fmt.Sprintf(`amends "%s"

name = "%s"
engine = "%s"
services {
`, filepath.ToSlash(filepath.Join(root, "dill.pkl")), stack, env.engine)
		for _, service := range [][2]string{{"local", local}, {"hub", "alpine:3.20"}, {"pinned", "alpine@" + digest}} {
			body += fmt.Sprintf(`  ["%s"] {
    image = "%s"
    restart = "no"
    pullPolicy = "never"
    stopGracePeriod = 1.s; command { "sleep"; "300" }
  }
`, service[0], service[1])
		}
		if err := os.WriteFile(cfg, []byte(body+"}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ids := func() (out [3]string) {
		t.Helper()
		for i, service := range []string{"local", "hub", "pinned"} {
			out[i] = runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", stack+"_"+service)
		}
		return out
	}
	up := func() {
		t.Helper()
		runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
		assertNoopPlan(t, bin, cfg, 3)
	}
	// recreatesLocal plans the one change and applies it.
	recreatesLocal := func(field string) {
		t.Helper()
		before := ids()
		out := runDill(t, false, bin, "-f", cfg, "plan", "--format", "json")
		var p planOutput
		if err := json.Unmarshal([]byte(out), &p); err != nil {
			t.Fatalf("parsing plan JSON: %v\n%s", err, out)
		}
		if p.Summary.Recreate != 1 || p.Summary.Noop != 2 || !strings.Contains(out, `"`+field+`"`) {
			t.Fatalf("plan should replace one service for %s: %+v\n%s", field, p.Summary, out)
		}
		up()
		if after := ids(); after[0] == before[0] || after[1] != before[1] || after[2] != before[2] {
			t.Fatalf("up should replace only the first: %v -> %v", before, after)
		}
	}

	write(first)
	cleanupStack(t, bin, cfg, stack)
	up()
	before := ids()
	up()
	if after := ids(); after != before {
		t.Fatalf("an unchanged up replaced containers: %v -> %v", before, after)
	}

	runEngine(t, env.engine, "tag", "docker.io/library/alpine:3.20", first)
	recreatesLocal("image_id")
	write(second)
	recreatesLocal("image")
}

// A NoTest service reports no health state, so readiness must not wait for one.
func TestDillNoTestHealthCheckIsReady(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-it-%s-notest-%d", env.engine, time.Now().UnixNano())
	cfg := filepath.Join(t.TempDir(), "compose.pkl")
	body := fmt.Sprintf(`amends "%s"

name = "%s"
engine = "%s"
services {
  ["dep"] {
    image = "docker.io/library/busybox:1.36"
    restart = "no"
    stopGracePeriod = 1.s; command { "sleep"; "300" }
    healthcheck = false
  }
  ["app"] {
    image = "docker.io/library/busybox:1.36"
    restart = "no"
    dependsOn { ["dep"] {} }
    stopGracePeriod = 1.s; command { "sleep"; "300" }
  }
}
`, filepath.ToSlash(filepath.Join(root, "dill.pkl")), stack, env.engine)
	if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cleanupStack(t, bin, cfg, stack)

	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	runDill(t, true, bin, "-f", cfg, "--timeout", "30s", "wait")
	if got := containerState(t, env.engine, stack+"_app"); got != "running" {
		t.Fatalf("app state = %q, want running", got)
	}
}

// An image's own HEALTHCHECK is inherited by the container, so a service that
// declares no check must not plan as drifted or be recreated by a second up.
func TestDillInheritedImageHealthCheckIsNotDrift(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-it-%s-imagehealth-%d", env.engine, time.Now().UnixNano())
	cfg := filepath.Join(t.TempDir(), "compose.pkl")
	tag := "localhost/dill-it-imagehealth:latest"

	runEngine(t, env.engine, "pull", "docker.io/library/busybox:1.36")
	dir := t.TempDir()
	dockerfile := "FROM docker.io/library/busybox:1.36\nHEALTHCHECK --interval=1s --timeout=1s CMD true\n"
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o644); err != nil {
		t.Fatal(err)
	}
	build := []string{"build", "-t", tag, dir}
	if env.engine == "podman" {
		build = []string{"build", "--format", "docker", "-t", tag, dir}
	}
	runEngine(t, env.engine, build...)
	t.Cleanup(func() {
		_ = exec.Command(engineBinaryName(env.engine), "rmi", "-f", tag).Run()
	})
	writeImageConfig(t, cfg, root, env.engine, stack, tag)
	cleanupStack(t, bin, cfg, stack)

	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	before := runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", stack+"_app")

	planOut := runDill(t, false, bin, "-f", cfg, "plan", "--format", "json")
	var p planOutput
	if err := json.Unmarshal([]byte(planOut), &p); err != nil {
		t.Fatalf("parsing plan JSON: %v\n%s", err, planOut)
	}
	if p.Summary.Noop != 1 || p.Summary.Recreate != 0 || strings.Contains(planOut, "health_test") {
		t.Fatalf("inherited image health check planned as drift: %+v\n%s", p.Summary, planOut)
	}

	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	if after := runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", stack+"_app"); after != before {
		t.Fatalf("second up recreated the container: %s -> %s", before, after)
	}
}

func TestDillPartialUpKeepsOtherServices(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-it-%s-partial-%d", env.engine, time.Now().UnixNano())
	cfg := filepath.Join(t.TempDir(), "compose.pkl")

	writePartialConfig(t, cfg, root, env.engine, stack, true)
	cleanupStack(t, bin, cfg, stack)

	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	if got := containerState(t, env.engine, stack+"_other"); got != "running" {
		t.Fatalf("other state = %q, want running", got)
	}

	// Stop the dependency, then bring up only app without deps. The dependency
	// must stay stopped and app must still start.
	runDill(t, true, bin, "-f", cfg, "stop", "dep")
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up", "--no-deps", "app")
	if got := containerState(t, env.engine, stack+"_dep"); got == "running" {
		t.Fatalf("dep was started by --no-deps")
	}
	if got := containerState(t, env.engine, stack+"_app"); got != "running" {
		t.Fatalf("app state = %q, want running", got)
	}

	// A partial up with deps must start dep again and still leave other alone.
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up", "app")
	if got := containerState(t, env.engine, stack+"_dep"); got != "running" {
		t.Fatalf("dep state = %q, want running", got)
	}
	if got := containerState(t, env.engine, stack+"_other"); got != "running" {
		t.Fatalf("other state = %q after partial up, want running", got)
	}

	// Full up retains omitted services, even if a replacement cannot start.
	writePartialConfig(t, cfg, root, env.engine, stack, false)
	good, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	broken := string(good)
	at := strings.LastIndex(broken, `command { "sleep"; "300" }`)
	if at < 0 {
		t.Fatal("missing app command in fixture")
	}
	broken = broken[:at] + strings.Replace(broken[at:], `command { "sleep"; "300" }`, `command { "/no-such-dill-command" }`, 1)
	if err := os.WriteFile(cfg, []byte(broken), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(bin, "-f", cfg, "--timeout", testTimeout(), "up").CombinedOutput(); err == nil {
		t.Fatalf("broken replacement started: %s", out)
	}
	if got := containerState(t, env.engine, stack+"_other"); got != "running" {
		t.Fatal("failed replacement pruned omitted service")
	}
	if err := os.WriteFile(cfg, good, 0600); err != nil {
		t.Fatal(err)
	}
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	if got := containerState(t, env.engine, stack+"_other"); got != "running" {
		t.Fatal("ordinary full up pruned omitted service")
	}
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up", "--prune")
	out := runDill(t, true, bin, "-f", cfg, "ps", "--format", "json")
	var rows []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatalf("parsing ps JSON: %v\n%s", err, out)
	}
	for _, row := range rows {
		if row.Name == stack+"_other" {
			t.Fatalf("other was not removed by full up: %s", out)
		}
	}
}

func TestDillLabelOnlyTeardown(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-it-%s-labels-%d", env.engine, time.Now().UnixNano())
	cfg := filepath.Join(t.TempDir(), "compose.pkl")

	writeConfig(t, cfg, root, env.engine, stack, "one")
	cleanupStack(t, bin, cfg, stack)

	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	if err := os.Remove(cfg); err != nil {
		t.Fatal(err)
	}

	// Without a config file, -p + --engine must still stop and remove.
	runDill(t, true, bin, "--engine", env.engine, "-p", stack, "stop")
	if got := containerState(t, env.engine, stack+"_app"); got == "running" {
		t.Fatalf("app state = %q after label-only stop", got)
	}

	runDill(t, true, bin, "--engine", env.engine, "-p", stack, "rm", "--yes")
	if names := stackContainerNames(t, env.engine, stack); names != "" {
		t.Fatalf("containers remain after label-only rm: %s", names)
	}

	// No containers left; down keeps the network on both engines.
	runDillDown(t, env.engine, stack, bin, "--engine", env.engine, "-p", stack, "down")

	// Recreate and tear down a running stack without the config.
	writeConfig(t, cfg, root, env.engine, stack, "one")
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	if err := os.Remove(cfg); err != nil {
		t.Fatal(err)
	}
	runDillDown(t, env.engine, stack, bin, "--engine", env.engine, "-p", stack, "down")
	if names := stackContainerNames(t, env.engine, stack); names != "" {
		t.Fatalf("containers remain after label-only down: %s", names)
	}
}

func TestDillStackScopedVolumes(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	stackA := "dill-it-" + env.engine + "-vol-a-" + suffix
	stackB := "dill-it-" + env.engine + "-vol-b-" + suffix
	cfgA := filepath.Join(t.TempDir(), "a.pkl")
	cfgB := filepath.Join(t.TempDir(), "b.pkl")

	writeVolumeStackConfig(t, cfgA, root, env.engine, stackA, `volumes { ["data"] {} }`, `mounts { ["/data"] { volume = "data" } }`)
	writeVolumeStackConfig(t, cfgB, root, env.engine, stackB, `volumes { ["data"] {} }`, `mounts { ["/data"] { volume = "data" } }`)

	t.Cleanup(func() {
		_ = exec.Command(engineBinaryName(env.engine), "volume", "rm", "-f", stackA+"_data").Run()
		_ = exec.Command(engineBinaryName(env.engine), "volume", "rm", "-f", stackB+"_data").Run()
	})
	cleanupStack(t, bin, cfgA, stackA)
	cleanupStack(t, bin, cfgB, stackB)

	runDill(t, true, bin, "-f", cfgA, "--timeout", testTimeout(), "up")
	runDill(t, true, bin, "-f", cfgB, "--timeout", testTimeout(), "up")

	if !volumeExists(t, env.engine, stackA+"_data") || !volumeExists(t, env.engine, stackB+"_data") {
		t.Fatalf("expected both %s_data volumes", env.engine)
	}
	vols := runDill(t, true, bin, "--engine", env.engine, "-p", stackA, "volumes", "--format", "json")
	if !strings.Contains(vols, stackA+"_data") {
		t.Fatalf("dill volumes did not list %s_data: %s", stackA, vols)
	}

	// Same logical volume, separate data.
	runEngine(t, env.engine, "run", "--rm", "-v", stackA+"_data:/data",
		"docker.io/library/busybox:1.36", "sh", "-c", "echo A > /data/marker")
	if out, err := runEngineRaw(t, env.engine, "run", "--rm", "-v", stackB+"_data:/data",
		"docker.io/library/busybox:1.36", "sh", "-c", "cat /data/marker"); err == nil {
		t.Fatalf("volumes are not isolated; B saw %q", out)
	}

	// B still uses the shared image: teardown A says that it is kept, keeps A's
	// volume and removes A's container.
	imageID := strings.TrimSpace(runEngine(t, env.engine, "inspect", "--format", "{{.Image}}", stackB+"_app"))
	out, err := exec.Command(bin, "-f", cfgA, "teardown", "--yes").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "image kept") || !strings.Contains(string(out), "busybox:1.36") || !strings.Contains(string(out), strings.TrimPrefix(imageID, "sha256:")) {
		t.Fatalf("teardown does not say that the image is kept: %v %s", err, out)
	}
	if names := stackContainerNames(t, env.engine, stackA); names != "" {
		t.Fatalf("A containers retained: %s", names)
	}
	if state := containerState(t, env.engine, stackB+"_app"); state != "running" {
		t.Fatalf("B container state = %s", state)
	}
	if !volumeExists(t, env.engine, stackA+"_data") {
		t.Fatal("A's volume was not retained")
	}
	if !volumeExists(t, env.engine, stackB+"_data") {
		t.Fatal("A's teardown removed B's volume")
	}
}

func TestDillExternalVolumePreserved(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-it-%s-external-%d", env.engine, time.Now().UnixNano())
	shared := fmt.Sprintf("dill-it-shared-%d", time.Now().UnixNano())
	cfg := filepath.Join(t.TempDir(), "compose.pkl")

	runEngine(t, env.engine, "volume", "create", shared)
	t.Cleanup(func() {
		_ = exec.Command(engineBinaryName(env.engine), "volume", "rm", "-f", shared).Run()
	})

	declaration := fmt.Sprintf(`volumes { ["data"] { ownership = "external"; engineName = "%s" } }`, shared)
	writeVolumeStackConfig(t, cfg, root, env.engine, stack, declaration, `mounts { ["/data"] { volume = "data" } }`)
	cleanupStack(t, bin, cfg, stack)

	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	runEngine(t, env.engine, "run", "--rm", "-v", shared+":/data",
		"docker.io/library/busybox:1.36", "sh", "-c", "echo keep > /data/marker")

	vols := runDill(t, true, bin, "--engine", env.engine, "-p", stack, "volumes", "--format", "json")
	if strings.Contains(vols, shared) {
		t.Fatalf("external volume was listed as owned: %s", vols)
	}

	if out, err := exec.Command(bin, "-f", cfg, "teardown", "--yes", "--delete-volumes").CombinedOutput(); err != nil {
		ids := strings.FieldsSeq(runEngine(t, env.engine, "ps", "-aq", "--filter", "ancestor=docker.io/library/busybox:1.36"))
		for id := range ids {
			detail, inspectErr := runEngineRaw(t, env.engine, "inspect", "--format", `{{.Id}} {{.Name}} {{.State.Status}} autoRemove={{.HostConfig.AutoRemove}} dill.stack={{index .Config.Labels "dill.stack"}} dill.service={{index .Config.Labels "dill.service"}}`, id)
			t.Logf("busybox container: %s (inspect error: %v)", detail, inspectErr)
		}
		t.Fatalf("teardown failed: %v\n%s", err, out)
	}
	if !volumeExists(t, env.engine, shared) {
		t.Fatal("teardown removed an external volume")
	}

	runEngine(t, env.engine, "pull", "docker.io/library/busybox:1.36")
	out, err := runEngineRaw(t, env.engine, "run", "--rm", "-v", shared+":/data",
		"docker.io/library/busybox:1.36", "sh", "-c", "cat /data/marker")
	if err != nil || strings.TrimSpace(out) != "keep" {
		t.Fatalf("external volume data lost: %q (err %v)", out, err)
	}
}

func TestDillComposeStyleVolumeReused(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-it-%s-migrate-%d", env.engine, time.Now().UnixNano())
	volume := stack + "_data"
	cfg := filepath.Join(t.TempDir(), "compose.pkl")

	runEngine(t, env.engine, "volume", "create", volume)
	t.Cleanup(func() {
		_ = exec.Command(engineBinaryName(env.engine), "volume", "rm", "-f", volume).Run()
	})
	runEngine(t, env.engine, "run", "--rm", "-v", volume+":/data",
		"docker.io/library/busybox:1.36", "sh", "-c", "echo migrated > /data/marker")

	writeVolumeStackConfig(t, cfg, root, env.engine, stack, `volumes { ["data"] {} }`, `mounts { ["/data"] { volume = "data" } }`)
	cleanupStack(t, bin, cfg, stack)
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")

	out := runDill(t, true, bin, "-f", cfg, "exec", "app", "cat", "/data/marker")
	if strings.TrimSpace(out) != "migrated" {
		t.Fatalf("pre-existing Compose-style volume was not reused: %q", out)
	}
}

func TestDillCommandUXWithoutEngineMutation(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-it-%s-ux-%d", env.engine, time.Now().UnixNano())
	cfg := filepath.Join(t.TempDir(), "compose.pkl")

	writeConfig(t, cfg, root, env.engine, stack, "one")
	runDill(t, true, bin, "-f", cfg, "validate", "--format", "json")
	runDill(t, true, bin, "-f", cfg, "config", "--format", "yaml")
	runDill(t, true, bin, "-f", cfg, "images", "--format", "json")
	runDill(t, true, bin, "-f", cfg, "doctor", "--format", "json")
	runDill(t, true, bin, "-f", cfg, "up", "--dry-run")
	runDill(t, true, bin, "-f", cfg, "init", "--dry-run")

	planOut := runDill(t, false, bin, "-f", cfg, "plan", "--format", "json")
	var p planOutput
	if err := json.Unmarshal([]byte(planOut), &p); err != nil {
		t.Fatalf("parsing changed plan JSON: %v\n%s", err, planOut)
	}
	if p.Summary.Create == 0 {
		t.Fatalf("expected plan to report creates, got %s", planOut)
	}

	diffOut := runDill(t, true, bin, "-f", cfg, "diff", "--format", "json")
	if err := json.Unmarshal([]byte(diffOut), &p); err != nil {
		t.Fatalf("parsing changed diff JSON: %v\n%s", err, diffOut)
	}
	if p.Summary.Create == 0 {
		t.Fatalf("expected diff to report creates, got %s", diffOut)
	}
}

type testEnv struct {
	engine string
}

func integrationEnv(t *testing.T) testEnv {
	t.Helper()
	engine := os.Getenv("DILL_TEST_ENGINE")
	if engine == "" {
		engine = os.Getenv("DILL_ENGINE")
	}
	if engine == "" {
		t.Skip("set DILL_TEST_ENGINE=docker or DILL_TEST_ENGINE=podman")
	}
	if engine != "docker" && engine != "podman" {
		t.Fatalf("unsupported DILL_TEST_ENGINE %q", engine)
	}
	return testEnv{engine: engine}
}

func testTimeout() string {
	if v := os.Getenv("DILL_TEST_TIMEOUT"); v != "" {
		return v
	}
	return "2m"
}

func runDillDown(t *testing.T, engine, stack, bin string, args ...string) {
	t.Helper()
	inspectID := func() string {
		output := runEngine(t, engine, "network", "inspect", stack)
		var networks []map[string]json.RawMessage
		if err := json.Unmarshal([]byte(output), &networks); err != nil || len(networks) != 1 {
			t.Fatalf("inspect network: %v output=%s", err, output)
		}
		for _, key := range []string{"Id", "ID", "id"} {
			var id string
			if json.Unmarshal(networks[0][key], &id) == nil && id != "" {
				return id
			}
		}
		t.Fatalf("network ID missing: %s", output)
		return ""
	}
	before := inspectID()
	out, err := exec.Command(bin, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("down: %v\n%s", err, out)
	}
	if after := inspectID(); after != before {
		t.Fatalf("network identity changed: before=%s after=%s", before, after)
	}
}

func cleanupStack(t *testing.T, bin, _ string, stack string) {
	t.Helper()
	engine := integrationEnv(t).engine
	t.Cleanup(func() {
		if os.Getenv("DILL_TEST_KEEP") == "1" && t.Failed() {
			t.Logf("keeping failed integration stack %s", stack)
			return
		}
		out, err := exec.Command(bin, "--engine", engine, "-p", stack, "down").CombinedOutput()
		if err != nil {
			t.Errorf("cleanup stack %s: %v\n%s", stack, err, out)
			return
		}
		// The integration test owns this unique, synthetic network and runs
		// against an isolated engine; down keeps it.
		if exec.Command(engineBinaryName(engine), "network", "inspect", stack).Run() == nil {
			if removeOut, removeErr := exec.Command(engineBinaryName(engine), "network", "rm", stack).CombinedOutput(); removeErr != nil {
				t.Errorf("cleanup test network %s: %v\n%s", stack, removeErr, removeOut)
			}
		}
	})
}

func writeConfig(t *testing.T, path, root, engine, stack, publicValue string) {
	t.Helper()
	schema := filepath.ToSlash(filepath.Join(root, "dill.pkl"))
	body := fmt.Sprintf(`amends "%s"

name = "%s"
engine = "%s"
services {
  ["app"] {
    image = "docker.io/library/busybox:1.36"
    restart = "no"
    environment {
      ["PUBLIC"] = "%s"
    }
    command { "sh"; "-c"; "echo ready > /tmp/ready; trap 'exit 0' TERM; while true; do sleep 1; done" }
    healthcheck {
      test = "test -f /tmp/ready"
      startPeriod = null
      interval = 1.s
      timeout = 1.s
      retries = 30
    }
  }
}
`, schema, stack, engine, publicValue)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeDataPlaneConfig(t *testing.T, path, root, engine, stack string) {
	t.Helper()
	schema := filepath.ToSlash(filepath.Join(root, "dill.pkl"))
	body := fmt.Sprintf(`amends "%s"

name = "%s"
engine = "%s"
services {
  ["app"] {
    image = "docker.io/library/busybox:1.36"
    restart = "no"
    ports { ["web"] { target = 8080; published = 0; hostIp = "127.0.0.1" } }
    command { "sh"; "-c"; "mkdir -p /www; echo hello > /www/index.html; echo alpha; echo beta; echo ready > /tmp/ready; httpd -f -p 8080 -h /www" }
    healthcheck {
      test = "test -f /tmp/ready"
      startPeriod = null
      interval = 1.s
      timeout = 1.s
      retries = 30
    }
  }
}
`, schema, stack, engine)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeImageConfig(t *testing.T, path, root, engine, stack, image string) {
	t.Helper()
	schema := filepath.ToSlash(filepath.Join(root, "dill.pkl"))
	body := fmt.Sprintf(`amends "%s"

name = "%s"
engine = "%s"
services {
  ["app"] {
    image = "%s"
    restart = "no"
    pullPolicy = "never"
    stopGracePeriod = 1.s; command { "sleep"; "300" }
  }
}
`, schema, stack, engine, image)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writePartialConfig(t *testing.T, path, root, engine, stack string, includeOther bool) {
	t.Helper()
	schema := filepath.ToSlash(filepath.Join(root, "dill.pkl"))
	other := ""
	if includeOther {
		other = `
    ["other"] {
      image = "docker.io/library/busybox:1.36"
      restart = "no"
      stopGracePeriod = 1.s; command { "sleep"; "300" }
    }`
	}
	body := fmt.Sprintf(`amends "%s"

name = "%s"
engine = "%s"
services {
  ["dep"] {
    image = "docker.io/library/busybox:1.36"
    restart = "no"
    stopGracePeriod = 1.s; command { "sleep"; "300" }
  }
  ["app"] {
    image = "docker.io/library/busybox:1.36"
    restart = "no"
    dependsOn { ["dep"] {} }
    stopGracePeriod = 1.s; command { "sleep"; "300" }
  }%s
}
`, schema, stack, engine, other)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeVolumeStackConfig(t *testing.T, path, root, engine, stack, declarations, mounts string) {
	t.Helper()
	schema := filepath.ToSlash(filepath.Join(root, "dill.pkl"))
	body := fmt.Sprintf(`amends "%s"

name = "%s"
engine = "%s"
%s
services {
  ["app"] {
    image = "docker.io/library/busybox:1.36"
    restart = "no"
    %s
    command { "sh"; "-c"; "trap 'exit 0' TERM; while true; do sleep 1; done" }
  }
}
`, schema, stack, engine, declarations, mounts)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeVolumeConfig(t *testing.T, path, root, engine, stack string) {
	t.Helper()
	schema := filepath.ToSlash(filepath.Join(root, "dill.pkl"))
	volume := stack + "-data"
	body := fmt.Sprintf(`amends "%s"

name = "%s"
engine = "%s"
volumes {
  ["%s"] {}
}
services {
  ["app"] {
    image = "docker.io/library/busybox:1.36"
    restart = "no"
    mounts { ["/data"] { volume = "%s" } }
    command { "sh"; "-c"; "echo ready > /tmp/ready; trap 'exit 0' TERM; while true; do sleep 1; done" }
    healthcheck {
      test = "test -f /tmp/ready"
      startPeriod = null
      interval = 1.s
      timeout = 1.s
      retries = 30
    }
  }
}
`, schema, stack, engine, volume, volume)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertExecOutput(t *testing.T, bin, cfg, want string) {
	t.Helper()
	out := runDill(t, true, bin, "-f", cfg, "exec", "app", "sh", "-c", "printf '%s\\n' \"$PUBLIC\"")
	if out != want {
		t.Fatalf("exec output = %q, want %q", out, want)
	}
}

func assertExecOutputCommand(t *testing.T, bin, cfg string, command []string, want string) {
	t.Helper()
	args := append([]string{"-f", cfg, "exec", "app"}, command...)
	out := runDill(t, true, bin, args...)
	if out != want {
		t.Fatalf("exec output = %q, want %q", out, want)
	}
}

func assertNoopPlan(t *testing.T, bin, cfg string, wantNoop int) {
	t.Helper()
	out := runDill(t, true, bin, "-f", cfg, "plan", "--format", "json")
	var p planOutput
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		t.Fatalf("parsing plan JSON: %v\n%s", err, out)
	}
	if p.Summary.Create != 0 || p.Summary.Recreate != 0 || p.Summary.Remove != 0 || p.Summary.Noop != wantNoop {
		t.Fatalf("unexpected plan summary: %+v\n%s", p.Summary, out)
	}
}

func assertNoopDiff(t *testing.T, bin, cfg string, wantNoop int) {
	t.Helper()
	out := runDill(t, true, bin, "-f", cfg, "diff", "--format", "json")
	var p planOutput
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		t.Fatalf("parsing diff JSON: %v\n%s", err, out)
	}
	if p.Summary.Noop != wantNoop {
		t.Fatalf("unexpected diff summary: %+v\n%s", p.Summary, out)
	}
}

func assertStatus(t *testing.T, bin, cfg, stack, engine, wantState string) {
	t.Helper()
	out := runDill(t, true, bin, "-f", cfg, "status", "--format", "json")
	var status statusOutput
	if err := json.Unmarshal([]byte(out), &status); err != nil {
		t.Fatalf("parsing status JSON: %v\n%s", err, out)
	}
	if status.Stack != stack || status.Engine != engine || status.Services != 1 {
		t.Fatalf("unexpected status header: %+v\n%s", status, out)
	}
	if len(status.Containers) != 1 || status.Containers[0].State != wantState {
		t.Fatalf("unexpected status containers: %+v\n%s", status.Containers, out)
	}
}

func assertStacks(t *testing.T, bin, engine, stack string) {
	t.Helper()
	out := runDill(t, true, bin, "--engine", engine, "stacks", "--format", "json")
	var stacks []stackOutput
	if err := json.Unmarshal([]byte(out), &stacks); err != nil {
		t.Fatalf("parsing stacks JSON: %v\n%s", err, out)
	}
	for _, s := range stacks {
		if s.Name == stack && s.Engine == engine && s.Containers > 0 {
			return
		}
	}
	t.Fatalf("stack %q not found in %s", stack, out)
}

func assertMissingConfiguredService(t *testing.T, bin, cfg string) {
	t.Helper()
	out := runDill(t, true, bin, "-f", cfg, "ps", "--all", "--format", "json")
	var rows []struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatalf("parsing ps --all JSON: %v\n%s", err, out)
	}
	if len(rows) != 1 || rows[0].State != "missing" {
		t.Fatalf("expected one missing configured service, got %s", out)
	}
}

func assertEmptyStack(t *testing.T, bin, cfg string) {
	t.Helper()
	out := runDill(t, true, bin, "-f", cfg, "ps", "--format", "json")
	var rows []any
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatalf("parsing ps JSON: %v\n%s", err, out)
	}
	if len(rows) != 0 {
		t.Fatalf("expected empty stack after down, got %s", out)
	}
}

func engineBinaryName(engine string) string {
	if engine == "podman" {
		return "podman"
	}
	return "docker"
}

func runEngineRaw(t *testing.T, engine string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(engineBinaryName(engine), args...)
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func volumeExists(t *testing.T, engine, name string) bool {
	t.Helper()
	_, err := runEngineRaw(t, engine, "volume", "inspect", name)
	return err == nil
}

func stackContainerNames(t *testing.T, engine, stack string) string {
	t.Helper()
	return strings.TrimSpace(runEngine(t, engine, "ps", "-a", "--filter", "label=dill.stack="+stack, "--format", "{{.Names}}"))
}

func containerState(t *testing.T, engine, name string) string {
	t.Helper()
	return runEngine(t, engine, "inspect", "--format", "{{.State.Status}}", name)
}

func runEngine(t *testing.T, engine string, args ...string) string {
	t.Helper()
	bin := engineBinaryName(engine)
	// The tests pull fixed tags, only to have them. One the engine has is not
	// pulled again: a registry limits how often it is asked.
	if args[0] == "pull" {
		if _, err := runEngineRaw(t, engine, "image", "inspect", args[len(args)-1]); err == nil {
			return ""
		}
	}
	for try := 1; ; try++ {
		cmd := exec.Command(bin, args...)
		cmd.Env = os.Environ()
		out, err := cmd.CombinedOutput()
		if err == nil {
			return strings.TrimSpace(string(out))
		}
		// A registry that drops one connection must not fail a 45-minute run.
		if args[0] != "pull" || try == 3 {
			t.Fatalf("%s %s failed: %v\n%s", bin, strings.Join(args, " "), err, out)
		}
		t.Logf("%s %s: trying again: %s", bin, strings.Join(args, " "), out)
		time.Sleep(time.Duration(try) * 5 * time.Second)
	}
}

func dillBinary(t *testing.T, root string) string {
	t.Helper()
	if bin := os.Getenv("DILL_BINARY"); bin != "" {
		return bin
	}
	bin := filepath.Join(t.TempDir(), "dill")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command("go", "build", "-tags", "containers_image_openpgp,exclude_graphdriver_devicemapper,exclude_graphdriver_btrfs", "-o", bin, "./cmd/dill")
	cmd.Dir = root
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("building dill: %v\n%s", err, out)
	}
	return bin
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot determine caller")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func runDill(t *testing.T, requireSuccess bool, bin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = os.Environ()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if requireSuccess && err != nil {
		t.Fatalf("%s %s failed: %v\nstdout:\n%s\nstderr:\n%s",
			bin, strings.Join(args, " "), err, stdout.String(), stderr.String())
	}
	return stdout.String()
}
