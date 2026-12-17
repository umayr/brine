//go:build integration

package integration

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umayr/dill/host"
)

// freePort is a host port nothing on this machine is using.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// Whether a service with published ports is running, stopped or crash-looping
// makes no difference to what is planned for it.
//
// DILL_UPGRADE_FROM names an older dill binary to create the stack with, to
// check that updating dill recreates nothing.
func TestPublishedPortsInEveryState(t *testing.T) {
	env := integrationEnv(t)
	repo := repoRoot(t)
	bin := dillBinary(t, repo)
	creator := bin
	if old := os.Getenv("DILL_UPGRADE_FROM"); old != "" {
		creator = old
	}
	stack := fmt.Sprintf("dill-it-ports-%d", time.Now().UnixNano())
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join(repo, "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	const image = "docker.io/library/busybox:1.36"
	port := func(published string, target int, more string) string {
		if published != "" {
			published = "published = " + published + "; "
		}
		return fmt.Sprintf("new { %starget = %d%s }\n", published, target, more)
	}
	fixed := func(target int, more string) string { return port(strconv.Itoa(freePort(t)), target, more) }
	network := func(alias string) string {
		return `networks = new Listing { new NetworkAttachment { network = "back"; aliases { "` + alias + `" } } }`
	}
	ports := fixed(80, "") + port("0", 80, "") + fixed(81, `; hostIp = "127.0.0.1"`) + port("0", 82, `; hostIp = "127.0.0.1"`) +
		fixed(83, `; hostIp = "0.0.0.0"`) + fixed(84, `; hostIp = "::1"`) + fixed(8000, "") + fixed(8001, "") +
		fixed(53, `; protocol = "udp"`)
	// Podman has no unpublished ports.
	unpublished := func(target int) string {
		if env.engine == "podman" {
			return ""
		}
		return port("", target, "")
	}
	ports += unpublished(90)
	body := fmt.Sprintf(`amends "dill.pkl"
config {
  name = %q
  engine = %q
  networks { new Network { name = "back" } }
  volumes { ["data"] {} }
  services {
    ["web"] {
      image = %q; command = List("sleep", "300"); %s
      ports { %s }
      mounts { new VolumeMount { volume = "data"; target = "/data" }; new BindMount { source = "/etc/hostname"; target = "/mounted" }; new TmpfsMount { target = "/a" }; new TmpfsMount { target = "/b" } }
    }
    ["loop"] {
      image = %q; command = List("sh", "-c", "sleep 1; exit 1"); restart = "always"; %s
      ports { %s }
    }
  }
}
`, stack, env.engine, image, network("www"), ports, image, network("looper"), port("0", 80, "")+unpublished(81))
	for name, content := range map[string]string{"dill.pkl": string(schema), "main.pkl": body} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	main := filepath.Join(root, "main.pkl")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	t.Cleanup(func() {
		_, _ = runEngineRaw(t, env.engine, "network", "rm", stack+"_back")
		_, _ = runEngineRaw(t, env.engine, "volume", "rm", stack+"_data")
	})
	cleanupStack(t, bin, main, stack)
	up := func(binary string, services ...string) {
		t.Helper()
		args := append([]string{"-f", main, "up"}, services...)
		if out, err := exec.CommandContext(ctx, binary, args...).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	up(creator)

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
		defer h.Close()
	}

	// Plans for as long as the crash loop needs to pass through its states.
	unchanged := func(when string, web host.Verb) {
		t.Helper()
		digests := map[string]int{}
		for n := 0; n < 30; n++ {
			out, err := exec.CommandContext(ctx, bin, "-f", main, "plan").CombinedOutput()
			if err != nil || !strings.Contains(string(out), "0 to create, 0 to recreate, 0 to remove") {
				t.Fatal(when, err, string(out))
			}
			if h == nil {
				continue
			}
			p, err := h.Plan(ctx, host.Request{Action: host.Up, Stack: stack, Recipe: &host.Recipe{Root: root, Entrypoint: "main.pkl"}})
			if err != nil {
				t.Fatal(when, err)
			}
			for _, c := range p.Changes {
				if c.Resource.Service == "web" && c.Verb != web {
					t.Fatal(when, "web", c.Verb, c.Fields)
				}
			}
			digests[p.Digest]++
		}
		if h != nil && len(digests) != 1 {
			t.Fatal(when, "digests", digests)
		}
	}
	unchanged("running", host.VerbNone)

	id := runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", stack+"_web")
	runEngine(t, env.engine, "stop", "-t", "0", stack+"_web")
	unchanged("stopped", host.VerbStart)
	up(bin, "web") // the looping one would fail the deployment
	if got := runEngine(t, env.engine, "inspect", "--format", "{{.Id}} {{.State.Running}}", stack+"_web"); got != id+" true" {
		t.Fatal("up replaced or did not start the stopped container", id, got)
	}
}
