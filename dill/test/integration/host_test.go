//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// hostSocket is the engine the fixtures run against.
func hostSocket(engine string) string {
	socket := os.Getenv("DILL_ENGINE_SOCKET")
	if socket == "" {
		if engine == "podman" {
			socket = os.Getenv("PODMAN_SOCKET")
		} else if socket = os.Getenv("DOCKER_HOST"); socket == "" {
			socket = "unix:///var/run/docker.sock"
		}
	}
	return socket
}

// host.Plan reports what dill up would do to a real engine, and changes nothing.
func TestHostPlanUp(t *testing.T) {
	env := integrationEnv(t)
	socket := hostSocket(env.engine)
	if !strings.HasPrefix(socket, "unix:///") {
		t.Skip("set DILL_ENGINE_SOCKET to a unix socket")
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
	repo := repoRoot(t)
	bin := dillBinary(t, repo)
	stack := fmt.Sprintf("dill-it-host-%d", time.Now().UnixNano())
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join(repo, "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("dill.pkl", string(schema))
	const image = "docker.io/library/busybox:1.36"
	service := `["%s"] { image = "` + image + `"; pullPolicy = "missing"; command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done"); environment { ["K"] = read("env:VALUE") } }`
	configure := func(names ...string) {
		var services []string
		for _, name := range names {
			services = append(services, fmt.Sprintf(service, name))
		}
		write("main.pkl", "amends \"dill.pkl\"\nconfig { engine = \""+env.engine+"\"; services {\n"+strings.Join(services, "\n")+"\n} }\n")
	}
	configure("web", "old")

	state := t.TempDir()
	if err := os.Chmod(state, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	h, err := host.Open(ctx, host.Options{Engine: host.EngineKind(env.engine), Socket: socket, StateDir: state,
		SecretsDir: "/run/dill/secrets", PklPath: pkl, PklCacheDir: t.TempDir()})
	if err != nil {
		var failure *host.Error
		errors.As(err, &failure)
		t.Fatal(err, failure.Detail)
	}
	forgetMarker(t, env.engine, state)
	defer h.Close()
	first, err := h.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := h.Info(ctx); err != nil || again.EngineID != first.EngineID || !strings.HasPrefix(first.EngineID, env.engine+":") {
		t.Fatal(first.EngineID, again.EngineID, err)
	}

	value := "planted-value-one"
	request := func() host.Request {
		return host.Request{Action: host.Up, Stack: stack, Recipe: &host.Recipe{Root: root, Entrypoint: "main.pkl", Variables: map[string]string{"VALUE": value}}}
	}
	plan := func(r host.Request) host.Plan {
		t.Helper()
		got, err := h.Plan(ctx, r)
		if err != nil {
			var failure *host.Error
			errors.As(err, &failure)
			t.Fatal(err, failure.Detail)
		}
		return got
	}
	verbs := func(p host.Plan) []string {
		var out []string
		for _, c := range p.Changes {
			if c.Resource.Kind == host.Container {
				out = append(out, c.Resource.Service+":"+string(c.Verb))
			}
		}
		slices.Sort(out)
		return out
	}
	pulled := func(p host.Plan) []string {
		var out []string
		for _, c := range p.Changes {
			if c.Verb == host.VerbPull {
				out = append(out, c.Resource.Name+" "+strings.Join(c.Services, ","))
			}
		}
		return out
	}
	expect := func(p host.Plan, want ...string) {
		t.Helper()
		if got := verbs(p); !slices.Equal(got, want) {
			t.Fatal(got, "want", want, p.Changes)
		}
	}

	// The same comparison as dill plan --format json reports.
	agrees := func(r host.Request) {
		t.Helper()
		args := []string{"--engine", env.engine, "-p", stack, "-f", filepath.Join(root, r.Recipe.Entrypoint), "plan", "--format", "json"}
		if r.Prune {
			args = append(args, "--prune")
		}
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = append(os.Environ(), "VALUE="+r.Recipe.Variables["VALUE"], "DILL_PKL_PATH="+pkl)
		out, err := cmd.Output()
		var exit *exec.ExitError
		// It exits 1 when there are changes; a failure prints an error instead.
		if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1 && !strings.Contains(string(out), `"error"`)) {
			t.Fatal(err, string(out))
		}
		var cli struct {
			Volumes, Networks []struct{ Name, Action string }
			Hooks             []struct {
				Phase, Job string
				Services   []string
				Manual     bool
			}
			Changes []struct {
				Service, Kind string
				Diffs         []struct{ Field, Before, After string }
			}
		}
		if err := json.Unmarshal(out, &cli); err != nil {
			t.Fatal(err, string(out))
		}
		var want, got []string
		for _, n := range cli.Networks {
			want = append(want, fmt.Sprint("network ", n.Name, " ", strings.HasPrefix(n.Action, "create"), n.Action == "reuse external"))
		}
		for _, v := range cli.Volumes {
			want = append(want, fmt.Sprint("volume ", v.Name, " ", strings.HasPrefix(v.Action, "create"), v.Action == "reuse external"))
		}
		for _, c := range cli.Changes {
			line := c.Service + " " + c.Kind
			for _, d := range c.Diffs {
				// The host leaves the raw hash out beside a difference that
				// says what changed; the CLI's JSON keeps it.
				if d.Field == "config_hash" && len(c.Diffs) > 1 {
					continue
				}
				line += fmt.Sprint(" ", d.Field, "=", d.Before, ">", d.After)
			}
			want = append(want, line)
		}
		for _, h := range cli.Hooks {
			want = append(want, fmt.Sprint("hook ", h.Phase, h.Job, h.Services, h.Manual))
		}
		p := plan(r)
		for _, c := range p.Changes {
			switch {
			case c.Verb == host.VerbPull || c.Verb == host.VerbKeep:
				continue
			case c.Resource.Kind != host.Container:
				got = append(got, fmt.Sprint(c.Resource.Kind, " ", c.Resource.Name, " ", c.Verb == host.VerbCreate, c.External))
				continue
			}
			// dill plan names a removal by its container, and calls a start
			// noop.
			name, kind := c.Resource.Service, string(c.Verb)
			if c.Verb == host.VerbRemove {
				name = c.Resource.Name
			}
			if c.Verb == host.VerbNone || c.Verb == host.VerbStart {
				kind = "noop"
			}
			line := name + " " + kind
			for _, f := range c.Fields {
				line += fmt.Sprint(" ", f.Name, "=", f.Before, ">", f.After)
			}
			got = append(got, line)
		}
		for _, h := range p.Hooks {
			got = append(got, fmt.Sprint("hook ", h.Phase, h.Job, h.Services, h.Manual))
		}
		// The host also lists the stack's own network and the plain volumes that
		// are created with the containers, which dill plan does not.
		got = slices.DeleteFunc(got, func(line string) bool {
			return (strings.HasPrefix(line, "network ") || strings.HasPrefix(line, "volume ")) && strings.HasSuffix(line, " true false") && !slices.Contains(want, line)
		})
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("differs from dill plan\nhost: %q\ncli:  %q", got, want)
		}
	}

	empty := plan(request())
	agrees(request())
	expect(empty, "old:create", "web:create")
	if !slices.ContainsFunc(empty.Changes, func(c host.Change) bool {
		return c.Resource.Kind == host.Network && c.Resource.Name == stack && c.Verb == host.VerbCreate
	}) {
		t.Fatal("a first plan does not list the stack's network", empty.Changes)
	}
	if len(empty.Digest) != 64 || plan(request()).Digest != empty.Digest {
		t.Fatal("digest is not repeatable", empty.Digest)
	}

	cleanupStack(t, bin, "", stack)
	up := exec.CommandContext(ctx, bin, "--engine", env.engine, "-p", stack, "-f", filepath.Join(root, "main.pkl"), "up")
	up.Env = append(os.Environ(), "VALUE="+value, "DILL_PKL_PATH="+pkl)
	if out, err := up.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}

	agrees(request())
	same := plan(request())
	expect(same, "old:none", "web:none")
	if same.Digest == empty.Digest || plan(request()).Digest != same.Digest {
		t.Fatal("digest of a running stack", same.Digest)
	}

	value = "planted-value-two"
	changed := plan(request())
	expect(changed, "old:recreate", "web:recreate")
	if changed.Digest == same.Digest {
		t.Fatal("digest ignored a variable")
	}
	for _, change := range changed.Changes {
		for _, field := range change.Fields {
			if strings.Contains(field.Before+field.After, "planted") || field.Name == "env.K" && !field.Redacted {
				t.Fatal("value shown", field)
			}
		}
	}
	agrees(request())
	value = "planted-value-one"

	runEngine(t, env.engine, "stop", "-t", "0", stack+"_web")
	stoppedPlan := plan(request())
	expect(stoppedPlan, "old:none", "web:start")
	if stoppedPlan.Digest == same.Digest {
		t.Fatal("digest ignored a stopped container")
	}

	configure("web")
	kept := plan(request())
	expect(kept, "old:keep", "web:start")
	// Not the digest of the same state without it: the recipe differs.
	if kept.Digest == stoppedPlan.Digest {
		t.Fatal("digest ignored the recipe")
	}
	pruning := request()
	pruning.Prune = true
	expect(plan(pruning), "old:remove", "web:start")

	selected := request()
	selected.Services, selected.ForceRecreate = []string{"web"}, true
	expect(plan(selected), "web:recreate")

	always := request()
	always.Pull = host.PullAlways
	if got := pulled(plan(always)); !slices.Equal(got, []string{image + " web"}) {
		t.Fatal(got)
	}
	if got := pulled(plan(request())); len(got) != 0 {
		t.Fatal("pulls a present image", got)
	}
	// The engine of the Host wins over the recipe's.
	other := map[string]string{"docker": "podman", "podman": "docker"}[env.engine]
	write("other.pkl", "amends \"main.pkl\"\nconfig { engine = \""+other+"\" }\n")
	overridden := request()
	overridden.Recipe.Entrypoint = "other.pkl"
	expect(plan(overridden), "old:keep", "web:start")

	write("missing.pkl", "amends \"main.pkl\"\nconfig { services { [\"web\"] { image = \"localhost/dill-absent:1\"; pullPolicy = \"never\" } } }\n")
	absent := request()
	absent.Recipe.Entrypoint = "missing.pkl"
	var failure *host.Error
	if _, err := h.Plan(ctx, absent); !errors.As(err, &failure) || failure.Reason != host.ReasonImageUnavailable {
		t.Fatal(err)
	}
	write("privileged.pkl", "amends \"main.pkl\"\nconfig { services { [\"web\"] { privileged = true } } }\n")
	privileged := request()
	privileged.Recipe.Entrypoint = "privileged.pkl"
	if _, err := h.Plan(ctx, privileged); !errors.As(err, &failure) || failure.Reason != host.ReasonPrivilegeRequired || !strings.Contains(failure.Detail, "web") {
		t.Fatal(err)
	}

	agrees(pruning)
	agrees(request())

	// A declared secret nobody is granted plans without config.name, as up does.
	write("ungranted.pkl", "amends \"main.pkl\"\nconfig { secrets { new { name = \"db\" } } }\n")
	ungranted := request()
	ungranted.Recipe.Entrypoint = "ungranted.pkl"
	expect(plan(ungranted), "old:keep", "web:start")
	ungranted.Stack = "Media_2"
	expect(plan(ungranted), "web:create")

	// A crash-looping service moves between states by itself: the same plan,
	// with the same digest, while it does. A change to it is one too.
	// Podman has no unpublished ports.
	unpublished := "new { target = 81 }"
	if env.engine == "podman" {
		unpublished = ""
	}
	write("loop.pkl", "amends \"main.pkl\"\nconfig { networks { new Network { name = \"back\" } }; services { [\"loop\"] { image = \""+image+"\"; pullPolicy = \"missing\"; command = List(\"sh\", \"-c\", \"sleep 1; exit 1\"); restart = \"always\"; "+
		"ports { new { published = 0; target = 80 }; new { published = 0; target = 53; protocol = \"udp\" }; "+unpublished+" }; networks = new Listing { new NetworkAttachment { network = \"back\"; aliases { \"looper\" } } } } } }\n")
	t.Cleanup(func() { _, _ = runEngineRaw(t, env.engine, "network", "rm", stack+"_back") })
	write("mended.pkl", "amends \"loop.pkl\"\nconfig { services { [\"loop\"] { command = List(\"sh\", \"-c\", \"trap 'exit 0' TERM; while true; do sleep 1; done\") } } }\n")
	looping := request()
	looping.Recipe.Entrypoint = "loop.pkl"
	start := exec.CommandContext(ctx, bin, "--engine", env.engine, "-p", stack, "-f", filepath.Join(root, "loop.pkl"), "up")
	start.Env = append(os.Environ(), "VALUE="+value, "DILL_PKL_PATH="+pkl)
	if out, err := start.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	mended := request()
	mended.Recipe.Entrypoint = "mended.pkl"
	for _, r := range []host.Request{looping, mended} {
		seen := map[string]int{}
		// By time, not by count: a slow machine plans less often, and the
		// states change on their own schedule.
		for n, started := 0, time.Now(); n < 10 || time.Since(started) < 10*time.Second; n++ {
			p := plan(r)
			verb := ""
			for _, c := range p.Changes {
				if c.Resource.Service == "loop" {
					verb = string(c.Verb)
				}
			}
			seen[verb+" "+p.Digest[:8]]++
			time.Sleep(100 * time.Millisecond)
		}
		if len(seen) != 1 {
			t.Error(r.Recipe.Entrypoint, seen)
		}
	}
	// Another container of the same name and configuration is another review.
	before := plan(looping).Digest
	replace := exec.CommandContext(ctx, bin, "--engine", env.engine, "-p", stack, "-f", filepath.Join(root, "loop.pkl"), "up", "--force-recreate", "loop")
	replace.Env = start.Env
	if out, err := replace.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	if plan(looping).Digest == before {
		t.Fatal("digest ignored a replaced container")
	}
	runEngine(t, env.engine, "rm", "-f", stack+"_loop")

	// Declared and external resources, a dependency that replaces its
	// dependant, and hooks.
	outside := stack + "-outside"
	runEngine(t, env.engine, "network", "create", outside)
	t.Cleanup(func() { runEngine(t, env.engine, "network", "rm", outside) })
	rich := func(value string) host.Request {
		write("rich.pkl", `amends "dill.pkl"
config {
  engine = "`+env.engine+`"
  networks { new { name = "outside"; ownership = "external"; engineName = "`+outside+`" } }
  volumes { ["data"] {} }
  jobs {
    ["migrate"] { image = "`+image+`"; command = List("true") }
    ["seed"] { image = "`+image+`"; command = List("true"); trigger = "manual" }
  }
  services {
    ["web"] {
      image = "`+image+`"
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
      environment { ["K"] = "`+value+`" }
      mounts { new VolumeMount { volume = "data"; target = "/data" } }
      networks { new { network = "outside" } }
    }
    ["app"] {
      image = "`+image+`"
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
      networks { new { network = "outside" } }
      dependsOn { new Dependency { service = "web"; onReplace = "recreate" } }
      hooks { beforeUp { new { job = "migrate" }; new { job = "seed" } } }
    }
  }
}
`)
		r := request()
		r.Recipe.Entrypoint = "rich.pkl"
		return r
	}
	declared := rich("one")
	agrees(declared)
	first1, second := plan(declared), plan(declared)
	if !reflect.DeepEqual(first1, second) {
		t.Fatal("two plans of one state differ", first1, second)
	}
	external := slices.ContainsFunc(first1.Changes, func(c host.Change) bool {
		return c.Resource.Kind == host.Network && c.External && c.Verb == host.VerbNone
	})
	if !external || len(first1.Hooks) != 2 {
		t.Fatal(first1.Changes, first1.Hooks)
	}
	// Planning changed nothing: the removed service is still there.
	runEngine(t, env.engine, "inspect", stack+"_old")
}
