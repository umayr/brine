//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The image becomes healthy only after imageHealthDelay, so start times show
// which dependents waited for it.
const imageHealthDelay = 10 * time.Second

func TestImageHealthCheckDependencyRealEngine(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dillhealth%d", time.Now().UnixNano())
	image := "localhost/" + stack + ":latest"

	dir := t.TempDir()
	dockerfile := fmt.Sprintf(`FROM docker.io/library/busybox:1.36
HEALTHCHECK --interval=1s --timeout=1s --retries=60 CMD test -f /tmp/ready
CMD ["sh", "-c", "trap 'exit 0' TERM; sleep %d; touch /tmp/ready; while true; do sleep 1; done"]
`, int(imageHealthDelay.Seconds()))
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0600); err != nil {
		t.Fatal(err)
	}
	build := []string{"build", "-t", image, dir}
	if env.engine == "podman" {
		// OCI images, Podman's default, cannot carry a HEALTHCHECK.
		build = append([]string{"build", "--format", "docker"}, build[1:]...)
	}
	runEngine(t, env.engine, build...)
	// Registered before cleanupStack so it runs after `dill down` (LIFO).
	t.Cleanup(func() { _ = exec.Command(engineBinaryName(env.engine), "rmi", "-f", image).Run() })

	file := filepath.Join(t.TempDir(), "compose.pkl")
	cleanupStack(t, bin, file, stack)
	write := func(dbImage, appCondition string) {
		t.Helper()
		command := `command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")`
		if dbImage == image {
			command = "" // keep the image's delayed-ready command
		}
		body := fmt.Sprintf(`amends %q
config { name = %q; engine = %q; services {
 ["db"] { image = %q; %s }
 ["app"] { image = "docker.io/library/busybox:1.36"; command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done"); dependsOn { new Dependency { service = "db"; condition = %q } } }
 ["other"] { image = "docker.io/library/busybox:1.36"; command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done"); dependsOn { new Dependency { service = "db" } } }
} }
`, filepath.Join(root, "dill.pkl"), stack, env.engine, dbImage, command, appCondition)
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	refuse := func(command string) {
		t.Helper()
		out, err := exec.Command(bin, "-f", file, "--timeout", testTimeout(), command).CombinedOutput()
		if err == nil || !strings.Contains(string(out), `service \"db\"`) || !strings.Contains(string(out), "HEALTHCHECK") {
			t.Fatalf("missing image check not refused: %v\n%s", err, out)
		}
	}

	// A missing image check fails before anything is created.
	const plain = "docker.io/library/busybox:1.36"
	write(plain, "healthy")
	refuse("up")
	if names := stackContainerNames(t, env.engine, stack); names != "" {
		t.Fatalf("created containers before refusing: %s", names)
	}
	if _, err := runEngineRaw(t, env.engine, "network", "inspect", stack); err == nil {
		t.Fatal("created the stack network before refusing")
	}

	write(image, "healthy")
	runDill(t, true, bin, "-f", file, "--timeout", testTimeout(), "up")
	startedAt := func(service string) time.Time {
		var at time.Time
		raw := runEngine(t, env.engine, "inspect", "--format", "{{json .State.StartedAt}}", stack+"_"+service)
		if err := json.Unmarshal([]byte(raw), &at); err != nil {
			t.Fatalf("start time %q: %v", raw, err)
		}
		return at
	}
	db := startedAt("db")
	if waited := startedAt("app").Sub(db); waited < imageHealthDelay {
		t.Fatalf("healthy dependent started %s after db, before it was healthy", waited)
	}
	if waited := startedAt("other").Sub(db); waited >= imageHealthDelay {
		t.Fatalf("ready dependent waited %s for the image health check", waited)
	}

	// Refusing a replacement leaves the running stack untouched.
	ids := func() string {
		return runEngine(t, env.engine, "inspect", "--format", "{{.Id}} {{.State.Running}}", stack+"_db", stack+"_app", stack+"_other")
	}
	before := ids()
	write(plain, "healthy")
	refuse("up")
	if after := ids(); after != before {
		t.Fatalf("mutated before refusing: %s -> %s", before, after)
	}

	// restart judges the existing container and refuses before stopping any.
	write(plain, "ready")
	runDill(t, true, bin, "-f", file, "--timeout", testTimeout(), "up")
	restarted := startedAt("db")
	write(plain, "healthy")
	refuse("restart")
	if !startedAt("db").Equal(restarted) || containerState(t, env.engine, stack+"_db") != "running" {
		t.Fatal("restart stopped services before refusing")
	}
}
