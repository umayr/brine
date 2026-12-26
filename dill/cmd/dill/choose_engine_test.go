package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// No test asks an engine of the machine it runs on, unless it means to: the
// others have Docker, and neither Podman nor its program is looked for.
func init() {
	os.Setenv("PODMAN_SOCKET", "unix:///nowhere")
	engineAt = func(context.Context, string) (string, string, error) { return "docker", "", nil }
}

// here puts stand-ins at the addresses of Docker and Podman. Each is what the
// engine there says it is, "docker" or "podman", or how it fails.
func here(t *testing.T, docker, podman string) (dockerAt, podmanAt string) {
	t.Helper()
	unsetEngineSocket(t)
	old := engineAt
	engineAt = orchestrator.EngineAt
	t.Cleanup(func() { engineAt = old })
	dir, err := os.MkdirTemp("/tmp", "dill-engines-") // the path of a socket is short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	at := func(name, answer string) string {
		path := filepath.Join(dir, name)
		if answer == "" {
			return "unix://" + path
		}
		listener, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		if answer == "stopped" { // the socket is left, and nobody listens
			listener.(*net.UnixListener).SetUnlinkOnClose(false)
			listener.Close()
			return "unix://" + path
		}
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			switch answer {
			case "docker":
				w.Header().Set("Api-Version", "1.47")
			case "podman":
				w.Header().Set("Api-Version", "1.41")
				w.Header().Set("Libpod-Api-Version", "5.4.0")
			case "old":
				w.Header().Set("Api-Version", "1.40")
			case "broken":
				w.Header().Set("Api-Version", "1.47")
				w.WriteHeader(http.StatusInternalServerError)
			}
		})}
		go server.Serve(listener)
		t.Cleanup(func() { server.Close() })
		if answer == "closed to us" {
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
		}
		return "unix://" + path
	}
	dockerAt, podmanAt = at("docker.sock", docker), at("podman.sock", podman)
	t.Setenv("DOCKER_HOST", dockerAt)
	t.Setenv("PODMAN_SOCKET", podmanAt)
	t.Setenv("CONTAINER_HOST", "")
	return dockerAt, podmanAt
}

// holding has the engines opened be fakes, of which some have the stack.
func holding(t *testing.T, what map[string]string) (opened *[]string) {
	t.Helper()
	opened = new([]string)
	old := engineFactory
	engineFactory = func(_ context.Context, kind, endpoint string) (orchestrator.Engine, error) {
		*opened = append(*opened, kind+endpoint)
		return holder{newFakeEngine(), what[kind]}, nil
	}
	t.Cleanup(func() { engineFactory = old })
	return opened
}

type holder struct {
	*fakeEngine
	has string
}

func (h holder) list(what string) ([]string, error) {
	if h.has == "error" {
		return nil, errors.New("the list was cut short")
	}
	if h.has == what {
		return []string{"app_" + what}, nil
	}
	return nil, nil
}
func (h holder) ListStack(context.Context, string) ([]string, error) { return h.list("web") }
func (h holder) ListJobs(context.Context, string) ([]string, error)  { return h.list("job") }
func (h holder) ListStackVolumes(context.Context, string) ([]string, error) {
	return h.list("volume")
}
func (h holder) ListStackNetworks(context.Context, string) ([]string, error) {
	return h.list("network")
}

func TestChooseEngine(t *testing.T) {
	for name, c := range map[string]struct {
		docker, podman string
		holds          map[string]string
		noStack        bool
		want, refused  string
		exit           int
	}{
		// The other has no socket, and this one nothing of the stack.
		"only Docker":                {docker: "docker", want: "docker"},
		"only Podman":                {podman: "podman", want: "podman"},
		"Podman at Docker's address": {docker: "podman", podman: "podman", want: "podman"},
		"Docker has it":              {docker: "docker", podman: "podman", holds: map[string]string{"docker": "web"}, want: "docker"},
		"Podman has a volume":        {docker: "docker", podman: "podman", holds: map[string]string{"podman": "volume"}, want: "podman"},
		"Podman has a network":       {docker: "docker", podman: "podman", holds: map[string]string{"podman": "network"}, want: "podman"},
		"Docker has a job":           {docker: "docker", podman: "podman", holds: map[string]string{"docker": "job"}, want: "docker"},

		"neither has it":                   {docker: "docker", podman: "podman", refused: `neither has something of stack app: write engine = "docker" or engine = "podman"`, exit: 2},
		"both have it":                     {docker: "docker", podman: "podman", holds: map[string]string{"docker": "web", "podman": "volume"}, refused: "both have something of stack app: write engine =", exit: 2},
		"both, no stack":                   {docker: "docker", podman: "podman", noStack: true, refused: "pass --engine docker or --engine podman", exit: 2},
		"a list fails":                     {docker: "docker", podman: "podman", holds: map[string]string{"docker": "web", "podman": "error"}, refused: "whether podman has stack app is unknown: the list was cut short", exit: 1},
		"none":                             {refused: "none answers. Tried unix:///tmp/dill-engines-", exit: 1},
		"Podman stopped":                   {docker: "docker", podman: "stopped", refused: "podman does not answer, so what it has is unknown: unix:///tmp/dill-engines-", exit: 1},
		"Docker stopped":                   {docker: "stopped", podman: "podman", refused: "docker does not answer, so what it has is unknown: unix:///tmp/dill-engines-", exit: 1},
		"Podman stopped, Docker has it":    {docker: "docker", podman: "stopped", holds: map[string]string{"docker": "web"}, refused: `start it, or write engine = "docker" or engine = "podman"`, exit: 1},
		"Podman stopped, no Docker":        {podman: "stopped", refused: "podman does not answer", exit: 1},
		"Podman stopped, no stack":         {docker: "docker", podman: "stopped", noStack: true, refused: "or pass --engine", exit: 1},
		"Docker fails":                     {docker: "broken", podman: "podman", refused: "whether docker is here is unknown", exit: 1},
		"Docker is old":                    {docker: "old", podman: "podman", refused: "is too old", exit: 1},
		"Podman is mute":                   {docker: "docker", podman: "mute", refused: "did not say which version it is", exit: 1},
		"Docker is ours?":                  {docker: "closed to us", podman: "podman", refused: "permission denied", exit: 1},
		"only Podman, at Docker's address": {docker: "podman", refused: "where podman answers: pass --engine-socket", exit: 1},
	} {
		t.Run(name, func(t *testing.T) {
			if c.docker == "closed to us" && os.Geteuid() == 0 {
				t.Skip("nothing is closed to root")
			}
			dockerAt, podmanAt := here(t, c.docker, c.podman)
			holding(t, c.holds)
			stack := "app"
			if c.noStack {
				stack = ""
			}
			got, err := chooseEngine(t.Context(), stack, commandOptions{})
			if c.refused == "" {
				if err != nil || got != c.want {
					t.Fatalf("%q, %v", got, err)
				}
				return
			}
			if err == nil || got != "" || !strings.Contains(err.Error(), c.refused) || exitCodeFor(err) != c.exit {
				t.Fatalf("%q, exit %d: %v", got, exitCodeFor(err), err)
			}
			if name == "none" && (!strings.Contains(err.Error(), dockerAt) || !strings.Contains(err.Error(), podmanAt)) {
				t.Errorf("an address is left out: %v", err)
			}
		})
	}
}

// What is named decides, and then no other engine is asked.
func TestNamedEngineDecides(t *testing.T) {
	dockerAt, podmanAt := here(t, "docker", "podman")
	recipe := testConfig()
	old := configLoader
	t.Cleanup(func() { configLoader = old })
	configLoader = func(context.Context, string, bool) (*config.DillConfig, error) {
		cfg := *recipe
		return &cfg, nil
	}
	for name, c := range map[string]struct {
		recipe string
		args   []string
		opened string
	}{
		"recipe":               {"podman", nil, "podman"},
		"flag":                 {"", []string{"--engine", "docker"}, "docker"},
		"flag over the recipe": {"podman", []string{"--engine", "docker"}, "docker"},
		"Docker's socket":      {"", []string{"--engine-socket", dockerAt}, "docker" + dockerAt},
		"Podman's socket":      {"", []string{"--engine-socket", podmanAt}, "podman" + podmanAt},
	} {
		t.Run(name, func(t *testing.T) {
			recipe.Engine = c.recipe
			opened := holding(t, nil)
			_, _, err := captureCommand(t, "", func() error { return run(append([]string{"status"}, c.args...)) })
			if err != nil || !slices.Equal(*opened, []string{c.opened}) {
				t.Errorf("opened %q: %v", *opened, err)
			}
		})
	}
	if _, _, err := captureCommand(t, "", func() error {
		recipe.Engine = ""
		return run([]string{"status", "--engine-socket", "/tmp/dill-engines-none.sock"})
	}); !errors.Is(err, orchestrator.ErrNoEngine) {
		t.Errorf("a socket without an engine: %v", err)
	}
}

// plan, diff, up --dry-run and status say which engine was taken, and nothing
// when the recipe names it.
func TestTakenEngineIsSaid(t *testing.T) {
	here(t, "docker", "")
	holding(t, nil)
	recipe := testConfig()
	old := configLoader
	t.Cleanup(func() { configLoader = old })
	configLoader = func(context.Context, string, bool) (*config.DillConfig, error) {
		cfg := *recipe
		return &cfg, nil
	}
	const said = "Engine: docker (the recipe names none)\n"
	for _, args := range [][]string{{"plan"}, {"diff"}, {"up", "--dry-run"}, {"status"}} {
		for _, named := range []string{"", "docker"} {
			recipe.Engine = named
			out, _, err := captureCommand(t, "", func() error { return run(args) })
			if err != nil && !errors.Is(err, errPlanHasChanges) {
				t.Fatalf("%q: %v", args, err)
			}
			if strings.Contains(out, said) != (named == "") {
				t.Errorf("%q with engine %q:\n%s", args, named, out)
			}
		}
	}
	for _, named := range []string{"", "docker"} {
		recipe.Engine = named
		out, _, _ := captureCommand(t, "", func() error { return run([]string{"plan", "--format", "json"}) })
		var plan struct{ Engine string }
		if err := json.Unmarshal([]byte(out), &plan); err != nil || (plan.Engine == "docker") != (named == "") {
			t.Errorf("with engine %q: %v\n%s", named, err, out)
		}
	}
}

// Without the recipe, the labels still say which engine has the stack.
func TestLabelsOnlyChoosesTheEngine(t *testing.T) {
	here(t, "docker", "podman")
	opened := holding(t, map[string]string{"docker": "volume"})
	withConfigLoader(t, func(context.Context, string, bool) (*config.DillConfig, error) {
		return nil, errors.New("broken config")
	})
	if _, _, err := captureCommand(t, "", func() error { return run([]string{"volumes", "-p", "app"}) }); err != nil || (*opened)[len(*opened)-1] != "docker" {
		t.Errorf("opened %q: %v", *opened, err)
	}
}

// What needs no engine looks for none, and says none.
func TestNoEngineIsLookedFor(t *testing.T) {
	unsetEngineSocket(t)
	t.Chdir(t.TempDir())
	if err := os.WriteFile("compose.pkl", []byte("output { renderer = new JsonRenderer {} }\nconfig = new Dynamic { name = \"app\"; services = new Mapping { [\"web\"] = new Dynamic { image = \"busybox\" } } }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	asked := false
	oldAt, oldFactory := engineAt, engineFactory
	t.Cleanup(func() { engineAt, engineFactory = oldAt, oldFactory })
	engineAt = func(context.Context, string) (string, string, error) {
		asked = true
		return "", "", errors.New("asked")
	}
	engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) {
		asked = true
		return nil, errors.New("opened")
	}
	for _, args := range [][]string{{"validate"}, {"config"}, {"config", "--format", "yaml"}, {"images"}, {"catalog"}, {"fmt"}} {
		out, _, err := captureCommand(t, "", func() error { return run(args) })
		if err != nil || asked || strings.Contains(out, "engine") || strings.Contains(out, "podman") {
			t.Errorf("%q: %v, asked %v\n%s", args, err, asked, out)
		}
	}
}
