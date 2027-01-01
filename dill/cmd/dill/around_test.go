package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// aroundEngine is the marked engine whose "save" command can fail. It records
// the commands and the stops in the order they came.
type aroundEngine struct {
	*markedFake
	fails bool
	seen  []string
}

func (e *aroundEngine) Exec(_ context.Context, _ string, command []string, _ string) (orchestrator.ExecResult, error) {
	e.seen = append(e.seen, command[0]+" "+strings.Join(e.changes, ","))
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
