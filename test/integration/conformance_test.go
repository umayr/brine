//go:build integration

// Conformance assertions shared by the Docker and Podman CI jobs: both run this
// package, and every case below is the same code on both engines. A case an
// engine cannot express is skipped with its reason, and the skips are listed in
// docs/design/conformance-current.md.

package integration

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

var createdField = regexp.MustCompile(`"created": "[^"]*",`)

// engineSnapshot is the engine's complete container, network, volume and image
// inventory. Equal snapshots mean nothing was created, removed, replaced,
// restarted, pulled or retagged.
func engineSnapshot(t *testing.T, engine string) string {
	t.Helper()
	rows := []string{}
	for _, resource := range []struct {
		kind string
		list []string
	}{
		{"container", []string{"ps", "-aq", "--no-trunc"}},
		{"network", []string{"network", "ls", "-q"}},
		{"volume", []string{"volume", "ls", "-q"}},
		{"image", []string{"images", "-q", "--no-trunc"}},
	} {
		ids := strings.Fields(runEngine(t, engine, resource.list...))
		sort.Strings(ids)
		for _, id := range ids {
			args := []string{resource.kind, "inspect", id}
			if resource.kind == "container" {
				args = []string{"inspect", "--format", "{{.Id}}|{{.State.Status}}|{{.State.StartedAt}}|{{json .Config.Labels}}", id}
			}
			state := runEngine(t, engine, args...)
			// Podman synthesizes its built-in network on every read, with a new
			// creation time each time.
			if resource.kind == "network" && strings.Contains(state, `"name": "podman",`) {
				state = createdField.ReplaceAllString(state, "")
			}
			rows = append(rows, resource.kind+"|"+id+"|"+state)
		}
	}
	sort.Strings(rows)
	return strings.Join(rows, "\n")
}

// assertZeroMutation requires dill to fail with the diagnostic and to leave the
// engine inventory exactly as it was.
func assertZeroMutation(t *testing.T, engine, bin, diagnostic string, args ...string) {
	t.Helper()
	before := engineSnapshot(t, engine)
	out, err := exec.Command(bin, args...).CombinedOutput()
	if err == nil || !strings.Contains(string(out), diagnostic) {
		t.Errorf("dill %v: want failure containing %q, got %v:\n%s", args, diagnostic, err, out)
	}
	if after := engineSnapshot(t, engine); after != before {
		t.Fatalf("dill %v changed the engine\nbefore:\n%s\nafter:\n%s", args, before, after)
	}
}

// preflightCase is one fault added to an otherwise valid pending change. Each
// fragment is Pkl spliced into the named place of preflightConfig.
type preflightCase struct {
	name, want                       string
	volumes, networks, app, services string
	jobs                             string
	args                             []string // replaces `up --prune`
	// afterPull marks checks that need an image, so they run after `always`
	// pulls and `--dry-run` does not reach them.
	afterPull bool
	onlyOn    string // engine that rejects this; the other skips
	skip      string // why onlyOn's counterpart, or both engines, skip
}

// The image of the pending new service. No other fixture uses it, so a pull
// before a preflight failure shows in the snapshot.
const preflightFreshImage = "docker.io/library/busybox:1.35.0"

func preflightConfig(root, engine, stack, freshPull string, tc preflightCase) string {
	return fmt.Sprintf(`amends %q
config {
  name = %q
  engine = %q
  volumes { ["new"] {}
%s
  }
  networks { new Network { name = "newnet" }
%s
  }
  jobs {
%s
  }
  services {
    ["app"] {
      image = "docker.io/library/busybox:1.36"
      command = List("sleep", "301")
%s
    }
    ["fresh"] {
      image = %q
      pullPolicy = %q
      command = List("sleep", "300")
      mounts { new VolumeMount { volume = "new"; target = "/data" } }
      networks { new NetworkAttachment { network = "newnet" } }
    }
%s
  }
}
`, filepath.ToSlash(filepath.Join(root, "dill.pkl")), stack, engine, tc.volumes, tc.networks, tc.jobs, tc.app, preflightFreshImage, freshPull, tc.services)
}

// The job left running so that a later hook finds no outcome.
const stuckCommand = `command = List("sleep", "900")`

// preflightCases lists every failure Dill promises to report before it changes
// anything.
func preflightCases(stack string) []preflightCase {
	busybox := `image = "docker.io/library/busybox:1.36"; command = List("sleep", "300")`
	service := func(name, fields string) string {
		return fmt.Sprintf("    [%q] {\n      %s\n      %s\n    }", name, busybox, fields)
	}
	foreignVolume := fmt.Sprintf(`["foreign"] { name = %q }`, stack+"-foreignvol")
	mountForeign := `mounts { new VolumeMount { volume = "foreign"; target = "/foreign" } }`
	attach := `networks { new NetworkAttachment { network = "other" } }`
	job := func(name, fields string) string {
		return fmt.Sprintf(`["%s"] { image = "docker.io/library/busybox:1.36"; %s }`, name, fields)
	}
	return []preflightCase{
		// Evaluation and schema.
		{name: "pkl-syntax", app: `environment {`, want: "pkl"},
		{name: "schema-type", app: `memLimit = "lots"`, want: "memLimit"},
		{name: "schema-unknown-property", app: `restarts = "always"`, want: "restarts"},
		{name: "missing-env-variable", app: `environment { ["TOKEN"] = read("env:DILL_CONFORMANCE_ABSENT") }`, want: "DILL_CONFORMANCE_ABSENT"},
		// Protected storage has no schema yet (#39, #41): declaring it fails.
		{name: "protected-storage", volumes: `["vault"] { protection = "retain" }`, want: "protection"},

		// Semantic validation.
		{name: "dependency-cycle", app: `dependsOn { new Dependency { service = "app" } }`, want: "cycle"},
		{name: "dependency-missing", app: `dependsOn { new Dependency { service = "absent" } }`, want: "absent"},
		{name: "reserved-label", app: `labels { ["dill.stack"] = "other" }`, want: "reserved"},
		{name: "healthy-dependency-without-check", app: `dependsOn { new Dependency { service = "quiet"; condition = "healthy" } }`,
			services: service("quiet", `healthcheck { test = new NoTest {} }`), want: "healthcheck"},
		{name: "undeclared-hook-job", app: `hooks { beforeUp { new { job = "absent" } } }`, want: "absent"},
		{name: "unknown-selection", args: []string{"up", "absent"}, want: "unknown service"},
		{name: "cycle-selected", app: `dependsOn { new Dependency { service = "app" } }`, args: []string{"up", "app"}, want: "cycle"},
		{name: "cycle-no-deps", app: `dependsOn { new Dependency { service = "app" } }`, args: []string{"up", "--no-deps", "app"}, want: "cycle"},

		// Privileged monitoring is denied without operator authorization (#41).
		{name: "privileged", app: `privileged = true`, want: "--allow-privileged"},
		{name: "host-pid", app: `pidMode = "host"`, want: "--allow-privileged"},
		{name: "dangerous-capability", app: `capAdd { "SYS_ADMIN" }`, want: "--allow-privileged"},

		// Foreign ownership and name conflicts.
		{name: "foreign-container", app: fmt.Sprintf(`containerName = %q`, stack+"-foreignctr"), want: "ownership conflict"},
		{name: "foreign-volume", volumes: foreignVolume, app: mountForeign, want: "ownership or labels differ"},
		{name: "foreign-network", networks: fmt.Sprintf(`new Network { name = "other"; engineName = %q }`, stack+"-foreignnet"),
			app: attach, want: "not owned by stack"},
		{name: "missing-external-volume", volumes: fmt.Sprintf(`["foreign"] { ownership = "external"; name = %q }`, stack+"-absentvol"),
			app: mountForeign, want: "is missing"},
		{name: "missing-external-network", networks: fmt.Sprintf(`new Network { name = "other"; ownership = "external"; engineName = %q }`, stack+"-absentnet"),
			app: attach, want: "does not exist"},

		// Checks that need image metadata.
		{name: "image-without-healthcheck", app: `dependsOn { new Dependency { service = "quiet"; condition = "healthy" } }`,
			services: service("quiet", ""), afterPull: true, want: "HEALTHCHECK"},
		{name: "locked-image-not-prepared", services: fmt.Sprintf(`    ["locked"] { image = "docker.io/library/busybox@sha256:%s"; pullPolicy = "never" }`, strings.Repeat("0", 64)),
			afterPull: true, want: "not prepared"},

		// Jobs a hook cannot run (#24): never run, or still running.
		{name: "manual-job-prerequisite", jobs: job("init", `trigger = "manual"; command = List("true")`),
			app: `hooks { beforeUp { new { job = "init" } } }`, afterPull: true, want: "no successful run"},
		{name: "unfinished-job", jobs: job("stuck", stuckCommand),
			app: `hooks { beforeUp { new { job = "stuck" } } }`, afterPull: true, want: "still running"},

		// Unsupported capabilities.
		{name: "podman-devices", onlyOn: "podman", skip: "Docker supports device mappings",
			app: `devices { new { hostPath = "/dev/null" } }`, want: "device mappings"},
		{name: "podman-bridge-mode", onlyOn: "podman", skip: "Docker passes network modes to the engine",
			services: service("moded", `networkMode = "bridge"`), want: "network mode"},
		{name: "podman-unpublished-port", onlyOn: "podman", skip: "Docker supports unpublished ports",
			app: `ports { new Port { target = 80 } }`, want: "unpublished port"},
		{name: "podman-local-log-driver", onlyOn: "podman", skip: "Docker has the local log driver",
			app: `logging = new LocalLogging {}`, want: "log driver"},
		{name: "podman-log-rotation", onlyOn: "podman", skip: "Docker supports logging maxFile",
			app: `logging = new JsonFileLogging { maxSize = 10.mib; maxFile = 3 }`, want: "maxFile"},
		{name: "podman4-multiple-networks", onlyOn: "podman", skip: "Docker has no attachment limit",
			app: `networks { new NetworkAttachment { network = "default" }; new NetworkAttachment { network = "newnet" } }`, want: "Podman 5"},
	}
}

func TestConformancePreflightFailuresMutateNothing(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-preflight-%s-%d", env.engine, time.Now().UnixNano())
	dir := t.TempDir()
	cfg := filepath.Join(dir, "compose.pkl")

	runEngine(t, env.engine, "pull", "docker.io/library/busybox:1.36")
	_, _ = runEngineRaw(t, env.engine, "rmi", "-f", preflightFreshImage)
	// Registered before cleanupStack so these run after `dill down` (LIFO).
	t.Cleanup(func() {
		for _, args := range [][]string{
			{"rm", "-f", stack + "-foreignctr"},
			{"volume", "rm", "-f", stack + "-foreignvol", stack + "_new"},
			{"network", "rm", stack + "-foreignnet", stack + "_newnet"},
			{"rmi", "-f", preflightFreshImage},
		} {
			if out, err := runEngineRaw(t, env.engine, args...); err != nil {
				t.Errorf("cleanup %v: %v: %s", args, err, out)
			}
		}
	})
	cleanupStack(t, bin, cfg, stack)

	// The running stack. The config under test changes "app" (recreate), drops
	// "extra" (removal with --prune) and adds a service with a new image,
	// volume and network, so a missed preflight has something to mutate.
	writeBaseline := fmt.Sprintf(`amends %q
config {
  name = %q
  engine = %q
  jobs { ["stuck"] { image = "docker.io/library/busybox:1.36"; %s } }
  services {
    ["app"] { image = "docker.io/library/busybox:1.36"; command = List("sleep", "300") }
    ["extra"] { image = "docker.io/library/busybox:1.36"; command = List("sleep", "300") }
  }
}
`, filepath.ToSlash(filepath.Join(root, "dill.pkl")), stack, env.engine, stuckCommand)
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(writeBaseline)
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	runEngine(t, env.engine, "volume", "create", stack+"-foreignvol")
	runEngine(t, env.engine, "network", "create", stack+"-foreignnet")
	runEngine(t, env.engine, "run", "-d", "--stop-timeout", "1", "--name", stack+"-foreignctr", "docker.io/library/busybox:1.36", "sleep", "900")
	// Cancelling Dill leaves the job running, with no recorded outcome.
	out, err := exec.Command(bin, "-f", cfg, "--timeout", "20s", "job", "stuck").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "outcome unknown") {
		t.Fatalf("job stuck: want an unknown outcome, got %v: %s", err, out)
	}

	for _, tc := range preflightCases(stack) {
		t.Run(tc.name, func(t *testing.T) {
			if tc.onlyOn != "" && tc.onlyOn != env.engine {
				t.Skipf("not a %s failure: %s", env.engine, tc.skip)
			}
			if tc.name == "podman4-multiple-networks" {
				if v := runEngine(t, env.engine, "version", "--format", "{{.Client.Version}}"); !strings.HasPrefix(v, "4.") {
					t.Skipf("Podman %s supports multiple network attachments", v)
				}
			}
			// A post-pull check legitimately pulls "always" images first.
			freshPull := "always"
			if tc.afterPull {
				freshPull = "missing"
			}
			write(preflightConfig(root, env.engine, stack, freshPull, tc))
			args := tc.args
			if args == nil {
				args = []string{"up", "--prune"}
			}
			run := append([]string{"-f", cfg, "--timeout", testTimeout()}, args...)
			assertZeroMutation(t, env.engine, bin, tc.want, run...)
			if !tc.afterPull {
				dry := append([]string{"-f", cfg, "--timeout", testTimeout(), args[0], "--dry-run"}, args[1:]...)
				assertZeroMutation(t, env.engine, bin, tc.want, dry...)
			}
		})
	}
	t.Run("stale-reviewed-selection", func(t *testing.T) {
		t.Skip("needs qualified coordination, which only Docker offers; covered by the Docker job's TestAlphaQualified tests (PREFLIGHT_MISMATCH)")
	})

	// Control: without a fault the same pending change does mutate.
	before := engineSnapshot(t, env.engine)
	write(preflightConfig(root, env.engine, stack, "always", preflightCase{}))
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up", "--prune")
	if engineSnapshot(t, env.engine) == before {
		t.Fatal("the fault-free change mutated nothing, so the cases above prove nothing")
	}
}

// Failures only the engine can find, when it creates the container, are not
// preflight failures. A missing bind source is one: on recreate the old
// container is already removed, so the service stays down. #39 ("Missing mount
// fails before disrupting a running application") is the fix.
func TestConformanceMissingBindSourceIsNotPreflighted(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-nobind-%s-%d", env.engine, time.Now().UnixNano())
	dir := t.TempDir()
	cfg := filepath.Join(dir, "compose.pkl")
	writePartialConfig(t, cfg, root, env.engine, stack, false)
	cleanupStack(t, bin, cfg, stack)
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	dep := runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", stack+"_dep")

	source := filepath.Join(dir, "absent")
	body := fmt.Sprintf(`amends %q
config {
  name = %q
  engine = %q
  services {
    ["dep"] { image = "docker.io/library/busybox:1.36"; command = List("sleep", "300") }
    ["app"] {
      image = "docker.io/library/busybox:1.36"
      command = List("sleep", "300")
      dependsOn { new Dependency { service = "dep" } }
      mounts { new BindMount { source = %q; target = "/data" } }
    }
  }
}
`, filepath.ToSlash(filepath.Join(root, "dill.pkl")), stack, env.engine, source)
	if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(bin, "-f", cfg, "--timeout", testTimeout(), "up").CombinedOutput()
	if err == nil || !strings.Contains(string(out), source) {
		t.Fatalf("want failure naming %s, got %v: %s", source, err, out)
	}
	if _, err := os.Stat(source); !os.IsNotExist(err) {
		t.Fatalf("the missing bind source was created: %v", err)
	}
	if got := runEngine(t, env.engine, "ps", "-aq", "--no-trunc", "--filter", "label=dill.stack="+stack); got != dep {
		t.Fatalf("containers after failed recreate = %q, want only dep %q", got, dep)
	}
	if state := containerState(t, env.engine, dep); state != "running" {
		t.Fatalf("dep state = %s", state)
	}
}
