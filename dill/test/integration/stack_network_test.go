//go:build integration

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

// A new stack does not join a network that has its name and is not its own, and
// one that runs on such a network goes on.
func TestStackNetworkIsItsOwn(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	const image = "docker.io/library/busybox:1.36"
	runEngine(t, env.engine, "pull", image)
	cfg := filepath.Join(t.TempDir(), "compose.pkl")
	write := func(stack, version, networks, attachment string) {
		t.Helper()
		body := fmt.Sprintf("amends %q\nconfig { name = %q; engine = %q; %s; services { [\"web\"] { image = %q; stopGracePeriod = 1.s; command = List(\"sleep\", \"1000\"); environment { [\"V\"] = %q }; %s } } }\n",
			filepath.Join(root, "dill.pkl"), stack, env.engine, networks, image, version, attachment)
		if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(want string) {
		t.Helper()
		for _, command := range []string{"plan", "up"} {
			out, err := exec.Command(bin, "-f", cfg, "--timeout", testTimeout(), command).CombinedOutput()
			if err == nil || !strings.Contains(string(out), want) {
				t.Errorf("%s: %v\n%s", command, err, out)
			}
		}
	}
	for _, name := range []string{"bridge", "default", "host", "none"} {
		write(name, "1", "", "")
		refused("a stack cannot be named")
	}

	stack := fmt.Sprintf("dill-net-%d", time.Now().UnixNano())
	runEngine(t, env.engine, "network", "create", stack)
	t.Cleanup(func() { runEngineOrEmpty(env.engine, "network", "rm", stack) })
	write(stack, "1", "", "")
	refused("is not owned by stack")

	// Declared as external it is meant.
	write(stack, "1", fmt.Sprintf(`networks { new Network { name = "shared"; ownership = "external"; engineName = %q } }`, stack),
		`networks { new NetworkAttachment { network = "shared" } }`)
	cleanupStack(t, bin, cfg, stack)
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")

	// Now it runs on that network, as a stack from before the check may.
	write(stack, "2", "", "")
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	if state := containerState(t, env.engine, stack+"_web"); state != "running" {
		t.Error("the container is", state)
	}
}

// The network is there only once something joins it, and one that nothing
// joins, as earlier versions made, is no change and goes with teardown.
func TestStackNetworkOnlyWhenUsed(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-unused-%d", time.Now().UnixNano())
	cfg := filepath.Join(t.TempDir(), "compose.pkl")
	exists := func() bool {
		_, err := runEngineRaw(t, env.engine, "network", "inspect", stack)
		return err == nil
	}
	write := func(services string) {
		t.Helper()
		body := fmt.Sprintf("amends %q\nconfig { name = %q; engine = %q; services { %s } }\n", filepath.Join(root, "dill.pkl"), stack, env.engine, services)
		if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	service := func(name, more string) string {
		return fmt.Sprintf(`[%q] { image = "docker.io/library/busybox:1.36"; command = List("sleep", "1000"); stopGracePeriod = 1.s; %s }; `, name, more)
	}
	up := func(services int) {
		t.Helper()
		runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
		assertNoopPlan(t, bin, cfg, services)
	}
	id := func() string { return runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", stack+"_web") }
	web := service("web", `networkMode = "none"`)
	write(web)
	cleanupStack(t, bin, cfg, stack)
	up(1)
	if exists() {
		t.Fatal("a stack that does not use its network has one")
	}
	runDill(t, true, bin, "-f", cfg, "down")
	runDill(t, true, bin, "-f", cfg, "teardown", "--yes")

	up(1)
	first := id()
	write(web + service("db", ""))
	up(2)
	if !exists() || id() != first {
		t.Fatal("network:", exists(), "web replaced:", id() != first)
	}

	// Nothing joins it any more, as in a stack of an earlier version.
	write(web)
	up(1)
	if !exists() || id() != first {
		t.Fatal("network:", exists(), "web replaced:", id() != first)
	}
	runDillDown(t, env.engine, stack, bin, "-f", cfg, "down")
	up(1)
	runDill(t, true, bin, "-f", cfg, "teardown", "--yes")
	if exists() {
		t.Fatal("teardown left the network")
	}
}
