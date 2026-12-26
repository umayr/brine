//go:build integration

package integration

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type cutoverItem struct {
	Kind     string `json:"kind"`
	Resource string `json:"resource"`
	Status   string `json:"status"`
	Detail   string `json:"detail"`
	Action   string `json:"action"`
}

func TestCutoverReportRealEngine(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	suffix := time.Now().UnixNano()
	stack := fmt.Sprintf("dillcut%d", suffix)
	project := fmt.Sprintf("cmpose%d", suffix)
	container := stack + "_app" // the name Dill would use for service "app"
	composeVolume := project + "_data"
	const image = "docker.io/library/busybox:1.36"

	write := func(name, volume string) string {
		file := filepath.Join(t.TempDir(), name)
		body := fmt.Sprintf(`amends %q
config {
  name = %q; engine = %q
  volumes { ["data"] %s }
  services { ["app"] { image = %q; stopGracePeriod = 1.s; command = List("sleep", "300"); mounts { new VolumeMount { volume = "data"; target = "/data" } } } }
}
`, filepath.Join(root, "dill.pkl"), stack, env.engine, volume, image)
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	unpinned := write("unpinned.pkl", "{}")
	pinned := write("pinned.pkl", fmt.Sprintf(`{ ownership = "external"; name = %q }`, composeVolume))

	// A stand-in for a Compose deployment, created through the engine directly.
	runEngine(t, env.engine, "volume", "create", composeVolume)
	t.Cleanup(func() {
		_, _ = runEngineRaw(t, env.engine, "rm", "-f", container)
		_, _ = runEngineRaw(t, env.engine, "volume", "rm", composeVolume)
	})
	runEngine(t, env.engine, "run", "-d", "--name", container,
		"--label", "com.docker.compose.project="+project, "--label", "com.docker.compose.service=app",
		"-v", composeVolume+":/data", image, "sleep", "300")
	originalID := runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", container)
	// Under Compose's default name, with no port: only the project label shows it.
	worker := project + "-worker-1"
	t.Cleanup(func() { _, _ = runEngineRaw(t, env.engine, "rm", "-f", worker) })
	runEngine(t, env.engine, "run", "-d", "--name", worker,
		"--label", "com.docker.compose.project="+project, "--label", "com.docker.compose.service=worker",
		"-v", composeVolume+":/data", image, "sleep", "300")

	cutover := func(file string) ([]cutoverItem, bool, int) {
		t.Helper()
		cmd := exec.Command(bin, "-f", file, "cutover", "--format", "json", "--compose-project", project)
		cmd.Env = os.Environ()
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		code := 0
		if err := cmd.Run(); err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatal(err)
			}
			code = exit.ExitCode()
		}
		var report struct {
			Ready bool          `json:"ready"`
			Stack string        `json:"stack"`
			Items []cutoverItem `json:"items"`
		}
		if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
			t.Fatalf("exit %d, stdout %q, stderr %q: %v", code, stdout.String(), stderr.String(), err)
		}
		if report.Stack != stack {
			t.Fatalf("stack %q", report.Stack)
		}
		return report.Items, report.Ready, code
	}
	has := func(items []cutoverItem, kind, resource string) bool {
		for _, it := range items {
			if it.Kind == kind && it.Resource == resource && it.Status == "action" {
				return true
			}
		}
		return false
	}
	assertUntouched := func(when string) {
		t.Helper()
		if got := runEngine(t, env.engine, "ps", "-a", "--filter", "label=dill.managed=true", "--filter", "label=dill.stack="+stack, "--format", "{{.Names}}"); got != "" {
			t.Fatalf("%s: cutover created Dill containers: %s", when, got)
		}
		if volumeExists(t, env.engine, stack+"_data") {
			t.Fatalf("%s: cutover created the managed volume", when)
		}
		if _, err := runEngineRaw(t, env.engine, "network", "inspect", stack); err == nil {
			t.Fatalf("%s: cutover created the stack network", when)
		}
		if !volumeExists(t, env.engine, composeVolume) {
			t.Fatalf("%s: Compose volume disappeared", when)
		}
	}

	// Unpinned configuration while the Compose container still runs.
	items, ready, code := cutover(unpinned)
	if code != 3 || ready {
		t.Fatalf("unpinned: exit %d ready %v items %+v", code, ready, items)
	}
	if !has(items, "compose-container", container) {
		t.Fatalf("no compose-container item: %+v", items)
	}
	if !has(items, "unreferenced-compose-volume", composeVolume) {
		t.Fatalf("no unreferenced-compose-volume item: %+v", items)
	}
	assertUntouched("unpinned")
	if got := runEngine(t, env.engine, "inspect", "--format", "{{.Id}} {{.State.Running}}", container); got != originalID+" true" {
		t.Fatalf("Compose container changed: %s", got)
	}

	// Pinned configuration but the Compose container still holds the name.
	items, ready, code = cutover(pinned)
	if code != 3 || ready || !has(items, "compose-container", container) || has(items, "unreferenced-compose-volume", composeVolume) {
		t.Fatalf("pinned, container present: exit %d ready %v items %+v", code, ready, items)
	}

	// The cutover window: the stack's owner removes the container; the volume stays.
	runEngine(t, env.engine, "rm", "-f", container)
	items, ready, code = cutover(pinned)
	if code != 3 || ready || !has(items, "compose-container", worker) {
		t.Fatalf("worker still running: exit %d ready %v items %+v", code, ready, items)
	}
	runEngine(t, env.engine, "rm", "-f", worker)
	items, ready, code = cutover(pinned)
	if code != 0 || !ready {
		t.Fatalf("pinned, container removed: exit %d ready %v items %+v", code, ready, items)
	}
	for _, it := range items {
		if it.Status == "action" {
			t.Fatalf("unexpected action: %+v", it)
		}
	}
	assertUntouched("pinned")
	if strings.Contains(runEngine(t, env.engine, "ps", "-a", "--format", "{{.Names}}"), container) {
		t.Fatal("cutover recreated the container")
	}
}
