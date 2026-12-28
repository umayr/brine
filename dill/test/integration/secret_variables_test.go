//go:build integration

// Secret variables: a container starts through Dill's helper, which sets the
// variable from the secret file, and no value is in its configuration.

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

// variableProbe is an image without a shell. It tells what it was started with,
// and runs until it gets SIGTERM.
const variableProbe = `package main

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	fmt.Printf("args=%q uid=%d pid=%d value=%q\n", os.Args[1:], os.Getuid(), os.Getpid(), os.Getenv("APP_PASSWORD"))
	if len(os.Args) > 1 && os.Args[1] == "once" {
		return
	}
	<-stop
	fmt.Println("sigterm")
	os.Exit(7)
}
`

func buildVariableProbe(t *testing.T, engine string) string {
	t.Helper()
	runEngine(t, engine, "pull", applyImage)
	dir := t.TempDir()
	for name, content := range map[string]string{
		"main.go":    variableProbe,
		"go.mod":     "module probe\n",
		"Dockerfile": "FROM scratch\nCOPY probe /probe\nENTRYPOINT [\"/probe\"]\nCMD [\"from-image\"]\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("go", "build", "-o", "probe", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOFLAGS=",
		"GOARCH="+runEngine(t, engine, "image", "inspect", "--format", "{{.Architecture}}", applyImage))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build the probe: %v\n%s", err, out)
	}
	image := fmt.Sprintf("localhost/dill-it-probe:%d", time.Now().UnixNano())
	runEngine(t, engine, "build", "-t", image, dir)
	t.Cleanup(func() { _, _ = runEngineRaw(t, engine, "rmi", image) })
	return image
}

func TestSecretVariables(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	secrets := filepath.Join(base, "secrets")
	t.Setenv("DILL_SECRETS_DIR", secrets)
	stack := fmt.Sprintf("dill-variables-%s-%d", env.engine, time.Now().UnixNano())
	cfg := filepath.Join(base, "compose.pkl")
	// "api" is read by containers that run as root, and "app" by the user that owns it.
	uid, gid := os.Getuid(), os.Getgid()
	user, group := uid, gid
	if user == 0 {
		user, group = 1000, 1000
	}
	image := buildVariableProbe(t, env.engine)
	const value = "SENTINEL-variable with spaces and $HOME"
	write := func(plainVariable string) {
		t.Helper()
		body := fmt.Sprintf(`amends %q
name = %q
engine = %q
secrets { "api"; "app" }
local api = new dill.SecretGrant { target = "/run/secrets/api"; uid = %d; gid = %d; variable = "APP_PASSWORD" }
local probe = %q
jobs {
  ["once"] { image = probe; command { "once" }; secrets { ["api"] = api } }
  ["denied"] { image = probe; command { "once" }; trigger = "manual"; user = "12345:12345"; secrets { ["api"] = api } }
}
services {
  default { restart = "no"; stopGracePeriod = 20.s }
  ["shell"] {
    image = %q
    command { "sh"; "-c"; #"trap 'echo sigterm; exit 7' TERM; echo "value=\"$APP_PASSWORD\" pid=$$"; sleep 300 & wait"# }
    secrets { ["api"] = api }
  }
  ["plain"] { image = probe; secrets { ["api"] = (api) { variable = %s } } }
  ["command"] { image = probe; command { "from-recipe" }; secrets { ["api"] = api } }
  ["init"] { image = probe; init = true; secrets { ["api"] = api } }
  ["user"] { image = probe; user = "%d:%d"; secrets { ["app"] { uid = %d; gid = %d; variable = "APP_PASSWORD" } } }
}
`, filepath.ToSlash(filepath.Join(root, "dill.pkl")), stack, env.engine, uid, gid, image, applyImage, plainVariable, user, group, user, group)
		body = strings.Replace(body, "\nname = ", "\nimport "+fmt.Sprintf("%q", filepath.ToSlash(filepath.Join(root, "dill.pkl")))+" as dill\nname = ", 1)
		if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(`"APP_PASSWORD"`)
	for name, owner := range map[string][2]int{"api": {uid, gid}, "app": {user, group}} {
		cmd := exec.Command(bin, "secrets", "write", "-p", stack, "--name", name, "--uid", fmt.Sprint(owner[0]), "--gid", fmt.Sprint(owner[1]), "--mode", "0400")
		// The one trailing newline that editors add is not part of the value.
		cmd.Stdin = strings.NewReader(value + "\n")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("secrets write: %v\n%s", err, out)
		}
	}
	run := func(program string, args ...string) (string, error) {
		t.Helper()
		out, err := exec.Command(program, append([]string{"-f", cfg, "--timeout", testTimeout()}, args...)...).CombinedOutput()
		if strings.Contains(string(out), "SENTINEL") {
			t.Fatalf("%v printed a value", args)
		}
		return string(out), err
	}
	dill := func(args ...string) string {
		t.Helper()
		out, err := run(bin, args...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return out
	}
	// down leaves a job's container as the record of its run.
	t.Cleanup(func() {
		if job, err := runEngineRaw(t, env.engine, "ps", "-a", "-q", "--filter", "label=dill.job-stack="+stack); err == nil && job != "" {
			_, _ = runEngineRaw(t, env.engine, append([]string{"rm", "-f"}, strings.Fields(job)...)...)
		}
	})
	cleanupStack(t, bin, cfg, stack)

	if env.engine == "podman" && runEngine(t, env.engine, "info", "--format", "{{.Host.Security.Rootless}}") == "true" {
		if out, err := run(bin, "up"); err == nil || !strings.Contains(out, "SECRET_FILES_UNSUPPORTED") {
			t.Fatalf("rootless up: %v\n%s", err, out)
		}
		return
	}

	// A Dill built without the helper refuses before it changes anything.
	bare := filepath.Join(base, "dill-without-helper")
	build := exec.Command("go", "build", "-tags", "containers_image_openpgp,exclude_graphdriver_devicemapper,exclude_graphdriver_btrfs", "-o", bare, "./cmd/dill")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	// Others may use the engine meanwhile: only what is the stack's counts.
	if out, err := run(bare, "up"); err == nil || !strings.Contains(out, "has no helper for secret variables") {
		t.Fatalf("up without a helper: %v\n%s", err, out)
	}
	if left := runEngine(t, env.engine, "ps", "-a", "-q", "--filter", "name="+stack); left != "" {
		t.Fatal("up without a helper made containers:", left)
	}
	if _, err := runEngineRaw(t, env.engine, "network", "inspect", stack); err == nil {
		t.Fatal("up without a helper made the network")
	}

	if out, _ := run(bin, "plan"); !strings.Contains(out, "variable.APP_PASSWORD") {
		t.Fatalf("plan does not name the variable:\n%s", out)
	}
	dill("up")
	dill("job", "once")

	logs := func(container string) string {
		t.Helper()
		out, err := exec.Command(engineBinaryName(env.engine), "logs", container).CombinedOutput()
		if err != nil {
			t.Fatalf("logs %s: %v\n%s", container, err, out)
		}
		return string(out)
	}
	// says waits for a line: a started container has not yet run.
	says := func(container, want string) {
		t.Helper()
		for range 100 {
			if strings.Contains(logs(container), want) {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("%s: no %q in:\n%s", container, want, logs(container))
	}
	got := fmt.Sprintf("value=%q", value)
	says(stack+"_shell", got+" pid=1")
	says(stack+"_plain", `args=["from-image"] uid=0 pid=1 `+got)
	says(stack+"_command", `args=["from-recipe"] uid=0 pid=1 `+got)
	says(stack+"_init", got)
	if strings.Contains(logs(stack+"_init"), "pid=1 ") {
		t.Fatal("init is not PID 1:", logs(stack+"_init"))
	}
	says(stack+"_user", fmt.Sprintf("uid=%d pid=1 %s", user, got))
	// A user that cannot read the file is told so, and the app does not start.
	if out, err := run(bin, "job", "denied"); err == nil || !strings.Contains(out, "126") {
		t.Fatalf("job denied: %v\n%s", err, out)
	}
	jobContainer := func(job string) string {
		t.Helper()
		return runEngine(t, env.engine, "ps", "-a", "--filter", "label=dill.job-stack="+stack, "--filter", "label=dill.job-name="+job, "--format", "{{.Names}}")
	}
	job, denied := jobContainer("once"), jobContainer("denied")
	says(job, `args=["once"] uid=0 pid=1 `+got)
	says(denied, "dill: secret api: cannot read /run/secrets/api: permission denied")
	inspect := func(container, format string) string {
		t.Helper()
		return runEngine(t, env.engine, "inspect", "--format", format, container)
	}
	if code := inspect(denied, "{{.State.ExitCode}}"); code != "126" {
		t.Fatal("denied exited", code)
	}

	names := []string{stack + "_shell", stack + "_plain", stack + "_command", stack + "_init", stack + "_user", job, denied}
	for _, name := range names {
		all := inspect(name, "{{json .}}")
		if strings.Contains(all, "SENTINEL") {
			t.Fatal(name, "has the value in its configuration")
		}
		if !strings.Contains(all, "/run/dill-env") || !strings.Contains(all, "/.helpers/env-") {
			t.Fatal(name, "has no helper:", all)
		}
	}
	if out := dill("plan", "--format", "json"); !strings.Contains(out, `"noop": 5`) || !strings.Contains(out, `"recreate": 0`) {
		t.Fatalf("an unchanged recipe is not a no-op:\n%s", out)
	}

	dill("stop")
	for _, name := range []string{stack + "_shell", stack + "_plain", stack + "_command", stack + "_init", stack + "_user"} {
		if code := inspect(name, "{{.State.ExitCode}}"); code != "7" || !strings.Contains(logs(name), "sigterm") {
			t.Fatal("SIGTERM did not reach", name, "which exited", code)
		}
	}

	write("null")
	if out, _ := run(bin, "plan"); !strings.Contains(out, "variable.APP_PASSWORD") || !strings.Contains(out, "secret api") {
		t.Fatalf("plan does not say that the variable goes:\n%s", out)
	}
	dill("up")
	says(stack+"_plain", `value=""`)
	if all := inspect(stack+"_plain", "{{json .}}"); strings.Contains(all, "/run/dill-env") {
		t.Fatal("the helper stayed:", all)
	}
}
