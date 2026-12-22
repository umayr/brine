//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// An unchanged stack stays unchanged. One stack sets every typed service field
// the engines can honor; after `up`, plan and diff report nothing to do and a
// second `up` recreates no container.
func TestDillUnchangedStackIsIdempotent(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-it-%s-idem-%d", env.engine, time.Now().UnixNano())
	dir := t.TempDir()
	cfg := filepath.Join(dir, "compose.pkl")

	// An image that defines its own HEALTHCHECK, for the inherited and NoTest cases.
	tag := fmt.Sprintf("localhost/dill-it-idem-%d:latest", time.Now().UnixNano())
	runEngine(t, env.engine, "pull", "docker.io/library/busybox:1.36")
	imgDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(imgDir, "Dockerfile"), []byte("FROM docker.io/library/busybox:1.36\nHEALTHCHECK --interval=1s --timeout=1s CMD true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	build := []string{"build", "-t", tag, imgDir}
	if env.engine == "podman" {
		build = []string{"build", "--format", "docker", "-t", tag, imgDir}
	}
	runEngine(t, env.engine, build...)
	// Registered before cleanupStack so it runs after `dill down` (LIFO).
	t.Cleanup(func() { _ = exec.Command(engineBinaryName(env.engine), "rmi", "-f", tag).Run() })

	absBind := filepath.Join(dir, "abs-bind")
	if err := os.MkdirAll(absBind, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "rel-bind"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Skipped when the engine in CI cannot honor the field. The reason is logged.
	optional := func(name, field string, flags ...string) string {
		args := append([]string{"run", "--rm"}, flags...)
		args = append(args, "docker.io/library/busybox:1.36", "true")
		if out, err := runEngineRaw(t, env.engine, args...); err != nil {
			t.Logf("skipping %s: the %s engine cannot apply it here: %s", name, env.engine, strings.TrimSpace(out))
			return ""
		}
		return field
	}
	cpuset := optional("cpuset", "cpuset { 0 }", "--cpuset-cpus", "0")
	initField := optional("init", "init = true", "--init")

	// The Podman adapter supports only the rotation size, and refuses maxFile and compress.
	logging := "logging = new JsonFileLogging { maxSize = 10.mib; maxFile = 3; compress = true }"
	if env.engine == "podman" {
		t.Log("logging maxFile and compress are skipped: the podman adapter does not support them")
		logging = "logging = new JsonFileLogging { maxSize = 10.mib }"
	}
	// The Podman adapter cannot express an unpublished container port.
	unpublished := `new Port { target = 83; protocol = "udp" }`
	if env.engine == "podman" {
		t.Log("unpublished container port is skipped: the podman adapter does not support it")
		unpublished = ""
	}
	// Podman before 5 allows one network attachment per service.
	defaultNet := `new NetworkAttachment { network = "default" }`
	if env.engine == "podman" {
		t.Log("the second network attachment is skipped: the CI Podman is older than 5")
		defaultNet = ""
	}
	platform := ""
	if p := hostPlatform(); p != "" {
		platform = fmt.Sprintf("platform = %q", p)
	}
	body := strings.NewReplacer(
		"@SCHEMA@", filepath.ToSlash(filepath.Join(root, "dill.pkl")),
		"@STACK@", stack,
		"@ENGINE@", env.engine,
		"@IMG@", tag,
		"@ABS@", filepath.ToSlash(absBind),
		"@CPUSET@", cpuset,
		"@INIT@", initField,
		"@PLATFORM@", platform,
		"@DEFAULTNET@", defaultNet,
		"@UNPUBLISHED@", unpublished,
		"@LOGGING@", logging,
		"@PORTA@", fmt.Sprint(freeHostPort(t)),
		"@PORTB@", fmt.Sprint(freeHostPort(t)),
	).Replace(`amends "@SCHEMA@"
config {
  name = "@STACK@"
  engine = "@ENGINE@"
  volumes { ["data"] {} }
  networks { new Network { name = "back" } }
  services {
    // A completed dependency.
    ["job"] {
      image = "docker.io/library/busybox:1.36"
      command = List("true")
    }
    // Network namespace owner: declared networks, aliases, ports, hostname.
    ["vpn"] {
      image = "docker.io/library/busybox:1.36"
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
      restart = "unless-stopped"
      hostname = "vpn-host"
      networks {
        @DEFAULTNET@
        new NetworkAttachment { network = "back"; aliases { "vpn-alias"; "vpn-two" } }
      }
      ports {
        new Port { target = 80; published = @PORTA@; hostIp = "127.0.0.1" }
        new Port { target = 81; published = @PORTB@ }
        new Port { target = 82; published = 0 }
        @UNPUBLISHED@
      }
    }
    // Namespace consumer with a declared health check and a completed dependency.
    ["web"] {
      image = "docker.io/library/busybox:1.36"
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
      networkOwner = "vpn"
      dependsOn {
        new Dependency { service = "vpn" }
        new Dependency { service = "job"; condition = "completed" }
      }
      environment { ["MODE"] = "web" }
      labels { ["example.role"] = "consumer" }
      healthcheck {
        test = new ShellTest { script = "true" }
        interval = 2.s
        timeout = 1.s
        retries = 3
        startPeriod = 1.s
      }
    }
    // The image's own HEALTHCHECK, inherited.
    ["inherit"] {
      image = "@IMG@"
      pullPolicy = "never"
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
    }
    // The image's HEALTHCHECK, disabled.
    ["notest"] {
      image = "@IMG@"
      pullPolicy = "never"
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
      healthcheck { test = new NoTest {} }
    }
    // Everything else.
    ["full"] {
      image = "docker.io/library/busybox:1.36"
      dependsOn { new Dependency { service = "inherit"; condition = "healthy" } }
      restart = "on-failure"
      restartRetries = 3
      user = "1000:1000"
      @INIT@
      entrypoint = List("sh", "-c")
      command = List("trap 'exit 0' TERM; while true; do sleep 1; done")
      environment {
        ["PLAIN"] = "value"
        ["WITH_EQUALS"] = "a=b=c"
        ["SPACED"] = "two words"
        ["EMPTY"] = ""
      }
      labels {
        ["example.team"] = "infra"
        ["example.empty"] = ""
        ["example.spaced"] = "two words"
      }
      healthcheck {
        test = new ExecTest { argv { "true" } }
        interval = 3.s
        timeout = 2.s
        retries = 2
        startPeriod = 500.ms
      }
      mounts {
        new VolumeMount { volume = "data"; target = "/data" }
        new BindMount { source = "@ABS@"; target = "/abs"; readOnly = true }
        new BindMount { source = "./rel-bind"; target = "/rel" }
        new TmpfsMount { target = "/scratch"; size = 8.mib; mode = 0o1777 }
        new TmpfsMount { target = "/plain" }
        new TmpfsMount { target = "/open"; nosuid = false; nodev = false; noexec = false }
      }
      hostname = "full-host"
      extraHosts {
        new ExtraHost { hostname = "db.example.test"; address = "10.1.2.3" }
        new ExtraHost { hostname = "gw.example.test"; address = "host-gateway" }
      }
      dns { "192.0.2.53" }
      dnsSearch { "example.test" }
      dnsOptions { "ndots:2" }
      @LOGGING@
      memLimit = 64.mib
      memReservation = 32.mib
      cpus = 0.5
      cpuShares = 512
      pidsLimit = 100
      @CPUSET@
      capDrop { "ALL" }
      capAdd { "NET_BIND_SERVICE" }
      noNewPrivileges = true
      readOnlyRootFilesystem = true
      groupAdd { 65532; 10 }
      @PLATFORM@
      workingDir = "/scratch"
      stopSignal = "SIGUSR1"
      stopGracePeriod = 2.s
      ulimits { ["nofile"] = new Ulimit { soft = 1024; hard = 2048 }; ["core"] = 0 }
      sysctls { ["net.core.somaxconn"] = "1234"; ["kernel.shm_rmid_forced"] = "1" }
      tty = true
      stdinOpen = true
      shmSize = 32.mib
    }
  }
}
`)
	if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cleanupStack(t, bin, cfg, stack)

	services := []string{"job", "vpn", "web", "inherit", "notest", "full"}
	ids := func() map[string]string {
		t.Helper()
		got := map[string]string{}
		for _, s := range services {
			got[s] = runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", stack+"_"+s)
		}
		return got
	}
	// Every service is a noop with no field difference, in plan and in diff.
	assertUnchanged := func(command string) {
		t.Helper()
		out := runDill(t, true, bin, "-f", cfg, command, "--format", "json")
		var p struct {
			Summary struct{ Create, Recreate, Remove, Noop int }
			Changes []struct {
				Service string
				Kind    string
				Diffs   []struct{ Field, Before, After string }
			}
		}
		if err := json.Unmarshal([]byte(out), &p); err != nil {
			t.Fatalf("parsing %s JSON: %v\n%s", command, err, out)
		}
		if p.Summary.Noop != len(services) || p.Summary.Create+p.Summary.Recreate+p.Summary.Remove != 0 {
			t.Errorf("%s summary = %+v, want %d noop:\n%s", command, p.Summary, len(services), out)
		}
		for _, c := range p.Changes {
			if c.Kind != "noop" || len(c.Diffs) != 0 {
				t.Errorf("%s: service %s is %s with diffs %+v", command, c.Service, c.Kind, c.Diffs)
			}
		}
	}

	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	before := ids()
	assertUnchanged("plan")
	assertUnchanged("diff")
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	for s, id := range ids() {
		if id != before[s] {
			t.Errorf("second up replaced %s: %s -> %s", s, before[s], id)
		}
	}
	assertUnchanged("plan")
	assertUnchanged("diff")
}

// freeHostPort returns a TCP port that was free a moment ago.
func freeHostPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}
