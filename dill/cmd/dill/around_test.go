package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/secretfiles"
)

// aroundEngine is the marked engine whose "save" command can fail. It records
// the commands and the stops in the order they came.
type aroundEngine struct {
	*markedFake
	fails bool
	seen  []string
	// says is what a failing "save" prints, and said runs as it does.
	says string
	said func()
}

func (e *aroundEngine) Exec(_ context.Context, _ string, command []string, _ string) (orchestrator.ExecResult, error) {
	e.seen = append(e.seen, command[0]+" "+strings.Join(e.changes, ","))
	if e.says != "" && command[0] == "save" {
		if e.said != nil {
			e.said()
		}
		return orchestrator.ExecResult{ExitCode: 1, Output: []byte(e.says + "\n")}, nil
	}
	if e.fails && command[0] == "save" {
		return orchestrator.ExecResult{ExitCode: 1, Output: []byte("disk full\n")}, nil
	}
	return orchestrator.ExecResult{}, nil
}

// The marked engine leaves a container's state as it was, which a start is
// told by.
func (e *aroundEngine) StopService(ctx context.Context, name string) error {
	err := e.markedFake.StopService(ctx, name)
	e.statuses["app_web"] = &orchestrator.ContainerStatus{State: "exited"}
	return err
}

func (e *aroundEngine) StartExisting(ctx context.Context, name string) error {
	err := e.markedFake.StartExisting(ctx, name)
	e.statuses["app_web"] = &orchestrator.ContainerStatus{State: "running"}
	return err
}

func (e *aroundEngine) StartService(ctx context.Context, stack string, svc *config.Service, name string, opts orchestrator.StartOptions) (string, error) {
	id, err := e.markedFake.StartService(ctx, stack, svc, name, opts)
	e.statuses["app_web"] = &orchestrator.ContainerStatus{State: "running"}
	return id, err
}

func newAroundEngine(t *testing.T, fails bool) (*aroundEngine, *config.DillConfig) {
	t.Helper()
	_, marker := agentFolder(t)
	engine := newFakeEngine()
	engine.statuses["app_web"] = &orchestrator.ContainerStatus{State: "running"}
	cfg := testConfig()
	cfg.Services["web"].Hooks = &config.LifecycleHooks{BeforeStop: []string{"save"}, AfterStart: []string{"open"}}
	cfg.Jobs = map[string]*config.Job{"save": {RunIn: "web", Command: []string{"save"}}, "open": {RunIn: "web", Command: []string{"open"}}}
	return &aroundEngine{markedFake: &markedFake{fakeEngine: engine, marker: marker}, fails: fails}, cfg
}

func (e *aroundEngine) ran() []string {
	var out []string
	for _, s := range e.seen {
		command, _, _ := strings.Cut(s, " ")
		out = append(out, command)
	}
	return out
}

// A beforeStop job that fails ends each command with nothing changed, and
// --stop-anyway stops all the same.
func TestCommandsRunBeforeStop(t *testing.T) {
	const failed = `service "web": beforeStop job "save" failed: disk full`
	for _, command := range []string{
		"up --force-recreate", "stop", "stop web", "restart", "restart web", "down", "down web", "teardown",
	} {
		t.Run(command, func(t *testing.T) {
			args := append([]string{"--yes", "--quiet"}, strings.Fields(command)...)
			engine, cfg := newAroundEngine(t, true)
			withTestRuntime(t, engine, cfg, func() {
				_, _, err := captureCommand(t, "", func() error { return run(args) })
				if err == nil || !strings.Contains(err.Error(), failed) {
					t.Fatal(err)
				}
			})
			pulls := func(change string) bool { return strings.HasPrefix(change, "pull ") }
			if len(slices.DeleteFunc(slices.Clone(engine.changes), pulls)) != 0 ||
				len(engine.removed) != 0 || !slices.Equal(engine.ran(), []string{"save"}) {
				t.Fatal(engine.changes, engine.removed, engine.seen)
			}

			engine, cfg = newAroundEngine(t, true)
			withTestRuntime(t, engine, cfg, func() {
				anyway := slices.Insert(slices.Clone(args), 3, "--stop-anyway")
				_, _, err := captureCommand(t, "", func() error { return run(anyway) })
				if err != nil {
					t.Fatal(err)
				}
			})
			if len(engine.changes) == 0 || len(engine.seen) == 0 ||
				!strings.HasPrefix(engine.seen[0], "save ") || strings.Contains(engine.seen[0], "stop") {
				t.Fatal(engine.changes, engine.seen)
			}
		})
	}
}

func TestCommandsRunAfterStart(t *testing.T) {
	for command, want := range map[string][]string{
		"up --force-recreate": {"save", "open"},
		"restart":             {"save", "open"},
		"stop":                {"save"},
		"down":                {"save"},
	} {
		t.Run(command, func(t *testing.T) {
			engine, cfg := newAroundEngine(t, false)
			withTestRuntime(t, engine, cfg, func() {
				_, _, err := captureCommand(t, "", func() error {
					return run(append([]string{"--yes", "--quiet"}, strings.Fields(command)...))
				})
				if err != nil {
					t.Fatal(err)
				}
			})
			if !slices.Equal(engine.ran(), want) {
				t.Fatal(engine.seen)
			}
		})
	}
}

func TestPlanNamesTheJobsAroundAStopAndAStart(t *testing.T) {
	engine, cfg := newAroundEngine(t, false)
	withTestRuntime(t, engine, cfg, func() {
		// A plan with changes ends with an error of its own.
		stdout, _, err := captureCommand(t, "", func() error { return run([]string{"plan"}) })
		if !strings.Contains(stdout, "beforeStop") || !strings.Contains(stdout, "afterStart") {
			t.Fatal(err, stdout)
		}
	})
	if len(engine.seen) != 0 || len(engine.changes) != 0 {
		t.Fatal(engine.seen, engine.changes)
	}
}

// A command that shows what an app said hides the values of the recipe and what
// its secret files hold, and leaves the line out where one cannot be read.
func TestCommandsHideWhatAnAppSays(t *testing.T) {
	const inFile, set, read = "made-up-key-in-a-file", "synthetic-token-1234", "made-up-variable-99"
	for name, lost := range map[string]bool{"read": false, "cannot be read": true} {
		t.Run(name, func(t *testing.T) {
			engine, cfg := newAroundEngine(t, false)
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(base, "secrets")
			t.Setenv("DILL_SECRETS_DIR", dir)
			root, err := secretfiles.NewRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			grant := secretfiles.Grant{UID: int64(os.Getuid()), GID: int64(os.Getgid()), Mode: 0o400}
			if err := root.Write("app", "api-key", grant, []byte(inFile+"\n")); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, "app", "api-key")
			owner := config.SecretGrant{Name: "api-key", Target: "/run/secrets/api-key", UID: int64(os.Getuid()), GID: int64(os.Getgid()), Mode: 0o400}
			cfg.Secrets = []config.SecretRequirement{{Name: "api-key"}}
			cfg.Services["web"].Secrets = []config.SecretGrant{owner}
			cfg.Services["web"].Environment = map[string]string{"TOKEN": set}
			recipe := filepath.Join(t.TempDir(), "compose.pkl")
			if err := os.WriteFile(recipe, []byte(`x = read("env:DILL_TEST_SAID")`), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("DILL_TEST_SAID", read)
			engine.says = "key " + inFile + " token " + set + " var " + read
			if lost {
				engine.said = func() {
					if err := os.Remove(file); err != nil {
						t.Error(err)
					}
				}
			}
			withTestRuntime(t, engine, cfg, func() {
				_, stderr, err := captureCommand(t, "", func() error { return run([]string{"-f", recipe, "--yes", "--quiet", "stop"}) })
				if err == nil {
					t.Fatal("stopped")
				}
				all := stderr + err.Error()
				for _, value := range []string{inFile, set, read} {
					if strings.Contains(all, value) {
						t.Fatal("shown: ", all)
					}
				}
				want := "key [redacted] token [redacted] var [redacted]"
				if lost {
					want = "left out"
				}
				if !strings.Contains(all, want) {
					t.Fatal(all)
				}
			})
		})
	}
}

// After a containerName change, up --prune removes the container under the old
// name: it is the service's by its labels, so it is asked and has its
// beforeStop job, in that container.
func TestUpOfARenamedServiceAsksTheOldContainer(t *testing.T) {
	renamed := func(cfg *config.DillConfig) { cfg.Services["web"].ContainerName = "web2" }
	t.Run("asked", func(t *testing.T) {
		engine, cfg := newAskedEngine(t)
		renamed(cfg)
		withTestRuntime(t, engine, cfg, func() {
			_, _, err := captureCommand(t, "", func() error { return run([]string{"--yes", "--quiet", "up", "--prune"}) })
			if err == nil || !strings.Contains(err.Error(), `job "idle" says not now`) {
				t.Fatal(err)
			}
		})
		if len(engine.removed) != 0 || !slices.Equal(engine.ran, []string{"app_web idle"}) {
			t.Fatal(engine.removed, engine.ran)
		}
	})
	t.Run("beforeStop", func(t *testing.T) {
		engine, cfg := newAroundEngine(t, true)
		renamed(cfg)
		withTestRuntime(t, engine, cfg, func() {
			_, _, err := captureCommand(t, "", func() error { return run([]string{"--yes", "--quiet", "up", "--prune"}) })
			if err == nil || !strings.Contains(err.Error(), `beforeStop job "save" failed: disk full`) {
				t.Fatal(err)
			}
		})
		if len(engine.removed) != 0 {
			t.Fatal(engine.removed)
		}
	})
	t.Run("planned", func(t *testing.T) {
		engine, cfg := newAroundEngine(t, false)
		cfg.Services["web"].Hooks.CanStop = []string{"idle"}
		cfg.Jobs["idle"] = &config.Job{RunIn: "web", Command: []string{"idle"}}
		renamed(cfg)
		withTestRuntime(t, engine, cfg, func() {
			stdout, _, err := captureCommand(t, "", func() error { return run([]string{"plan", "--prune"}) })
			if !strings.Contains(stdout, "web is asked before it stops: idle") || !strings.Contains(stdout, "beforeStop") {
				t.Fatal(err, stdout)
			}
			// Without --prune up keeps the container, and stops nothing.
			stdout, _, err = captureCommand(t, "", func() error { return run([]string{"plan"}) })
			if strings.Contains(stdout, "is asked") || strings.Contains(stdout, "beforeStop") {
				t.Fatal(err, stdout)
			}
		})
	})
}
