//go:build integration

package integration

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fmt"

	"github.com/umayr/brine/dill/host"
)

// A service sharing the network of a crash-looping one plans as it would
// otherwise, and up replaces it only when the owner can be joined.
func TestCrashLoopingNetworkOwner(t *testing.T) {
	env := integrationEnv(t)
	repo := repoRoot(t)
	bin := dillBinary(t, repo)
	stack := fmt.Sprintf("dill-it-owner-%d", time.Now().UnixNano())
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const image = "docker.io/library/busybox:1.36"
	// The owner crashes on every start once it has been told to.
	const owner = `"sh", "-c", "if [ -f /crash ]; then sleep 1; exit 1; fi; trap 'exit 0' TERM; while true; do sleep 1; done"`
	published := freePort(t)
	recipe := func(name, ownerCommand, value, extra string) string {
		body := fmt.Sprintf(`amends %q
config {
  name = %q
  engine = %q
  networks { new Network { name = "back" } }
  services {
    ["vpn"] { image = %q; command = List(%s); restart = "always"; ports { new { published = %d; target = 80; hostIp = "127.0.0.1" }; new { published = 0; target = 81 } }; networks = new Listing { new NetworkAttachment { network = "back"; aliases { "gateway" } } } }
    ["web"] { image = %q; command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done"); networkOwner = "vpn"; environment { ["K"] = %q } }
    %s
  }
}
`, filepath.Join(repo, "dill.pkl"), stack, env.engine, image, ownerCommand, published, image, value, extra)
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	run := func(path string, args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, bin, append([]string{"-f", path}, args...)...).CombinedOutput()
		return string(out), err
	}
	must := func(path string, args ...string) {
		t.Helper()
		if out, err := run(path, args...); err != nil {
			t.Fatal(args, err, out)
		}
	}
	id := func(service string) string {
		t.Helper()
		return runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", stack+"_"+service)
	}
	t.Cleanup(func() { _, _ = runEngineRaw(t, env.engine, "network", "rm", stack+"_back") })
	cleanupStack(t, bin, "", stack)
	main := recipe("main.pkl", owner, "one", "")
	// Down with the recipe removes consumers before their owner.
	t.Cleanup(func() {
		if out, err := exec.Command(bin, "-f", main, "down").CombinedOutput(); err != nil {
			t.Log(err, string(out))
		}
	})
	must(main, "up")

	socket := hostSocket(env.engine)
	var h *host.Host
	if strings.HasPrefix(socket, "unix:///") {
		pkl := os.Getenv("DILL_PKL_PATH")
		if pkl == "" {
			if pkl, err = exec.LookPath("pkl"); err != nil {
				t.Fatal("pinned Pkl required")
			}
		}
		if pkl, err = filepath.Abs(pkl); err != nil {
			t.Fatal(err)
		}
		state := t.TempDir()
		if err := os.Chmod(state, 0o700); err != nil {
			t.Fatal(err)
		}
		if h, err = host.Open(ctx, host.Options{Engine: host.EngineKind(env.engine), Socket: socket, StateDir: state,
			SecretsDir: "/run/dill/secrets", PklPath: pkl, PklCacheDir: t.TempDir()}); err != nil {
			t.Fatal(err)
		}
		forgetMarker(t, env.engine, state)
		defer h.Close()
		schema, err := os.ReadFile(filepath.Join(repo, "dill.pkl"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "dill.pkl"), schema, 0o600); err != nil {
			t.Fatal(err)
		}
		// The confined recipe cannot amend a file outside its root.
		body, err := os.ReadFile(main)
		if err != nil {
			t.Fatal(err)
		}
		local := strings.Replace(string(body), filepath.Join(repo, "dill.pkl"), "dill.pkl", 1)
		if err := os.WriteFile(filepath.Join(root, "host.pkl"), []byte(local), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	runEngine(t, env.engine, "exec", stack+"_vpn", "touch", "/crash")
	runEngine(t, env.engine, "restart", "-t", "0", stack+"_vpn")

	seen := map[string]int{}
	for n, started := 0, time.Now(); n < 10 || time.Since(started) < 12*time.Second; n++ {
		out, err := run(main, "plan", "--format", "json")
		var exit *exec.ExitError
		if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1) || strings.Contains(out, `"error"`) || strings.Contains(out, `"recreate": 1`) {
			t.Fatal("dill plan", err, out)
		}
		if h == nil {
			continue
		}
		p, err := h.Plan(ctx, host.Request{Action: host.Up, Stack: stack, Recipe: &host.Recipe{Root: root, Entrypoint: "host.pkl"}})
		if err != nil {
			var failure *host.Error
			errors.As(err, &failure)
			t.Fatal(err, failure.Detail)
		}
		for _, c := range p.Changes {
			if c.Resource.Service == "web" && c.Verb != host.VerbNone {
				t.Fatal("consumer", c.Verb, c.Fields)
			}
		}
		seen[p.Digest]++
	}
	if h != nil && len(seen) != 1 {
		t.Fatal("digests", seen)
	}

	// A consumer cannot join a crash-looping owner: the old one stays.
	before := id("web")
	for name, path := range map[string]string{
		"recreate": recipe("changed.pkl", owner, "two", ""),
		"create": recipe("added.pkl", owner, "one",
			fmt.Sprintf(`["more"] { image = %q; command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done"); networkOwner = "vpn" }`, image)),
	} {
		out, err := run(path, "--timeout", "20s", "up")
		if err == nil || !strings.Contains(out, "vpn") {
			t.Fatal(name, "must fail naming the owner", err, out)
		}
		t.Log(name, out)
		if id("web") != before {
			t.Fatal(name, "replaced the consumer")
		}
	}

	// A recipe that repairs the owner succeeds.
	mended := recipe("mended.pkl", `"sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done; :"`, "two", "")
	must(mended, "up")

	// A stopped owner is started and its consumer replaced, as before.
	runEngine(t, env.engine, "stop", "-t", "0", stack+"_vpn")
	out, err := run(mended, "plan")
	if !strings.Contains(out, "networkOwnerState") {
		t.Fatal(err, out)
	}
	before = id("web")
	must(mended, "up")
	if id("web") == before {
		t.Fatal("consumer of a stopped owner was kept")
	}
}
