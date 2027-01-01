package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// askedEngine is the marked engine with a command that says no.
type askedEngine struct {
	*markedFake
	ran []string
}

func (e *askedEngine) Exec(_ context.Context, id string, command []string, _ string) (orchestrator.ExecResult, error) {
	e.ran = append(e.ran, id+" "+strings.Join(command, " "))
	return orchestrator.ExecResult{ExitCode: 1, Output: []byte("3 players online\n")}, nil
}

func newAskedEngine(t *testing.T) (*askedEngine, *config.DillConfig) {
	t.Helper()
	_, marker := agentFolder(t)
	engine := newFakeEngine()
	engine.statuses["app_web"] = &orchestrator.ContainerStatus{State: "running"}
	cfg := testConfig()
	cfg.Services["web"].Hooks = &config.LifecycleHooks{CanStop: []string{"idle"}}
	cfg.Jobs = map[string]*config.Job{"idle": {RunIn: "web", Command: []string{"idle"}}}
	return &askedEngine{markedFake: &markedFake{fakeEngine: engine, marker: marker}}, cfg
}

// A no ends each command that stops a service, on one line, with nothing
// changed. --stop-anyway asks nobody.
func TestCommandsAskBeforeTheyStop(t *testing.T) {
	const no = `service "web": job "idle" says not now: 3 players online`
	for _, command := range []string{
		"up --force-recreate", "stop", "stop web", "restart", "restart web", "down", "down web", "teardown",
	} {
		t.Run(command, func(t *testing.T) {
			engine, cfg := newAskedEngine(t)
			args := append([]string{"--yes", "--quiet"}, strings.Fields(command)...)
			withTestRuntime(t, engine, cfg, func() {
				_, _, err := captureCommand(t, "", func() error { return run(args) })
				if err == nil || !strings.Contains(err.Error(), no) || strings.Contains(err.Error(), "\n") {
					t.Fatal(err)
				}
			})
			if len(engine.changes) != 0 || len(engine.removed) != 0 || !slices.Equal(engine.ran, []string{"app_web idle"}) {
				t.Fatal(engine.changes, engine.removed, engine.ran)
			}

			engine, cfg = newAskedEngine(t)
			withTestRuntime(t, engine, cfg, func() {
				// A command's flags come before its services.
				anyway := slices.Insert(slices.Clone(args), 3, "--stop-anyway")
				_, _, err := captureCommand(t, "", func() error { return run(anyway) })
				if err != nil {
					t.Fatal(err)
				}
			})
			if len(engine.changes) == 0 || len(engine.ran) != 0 {
				t.Fatal(engine.changes, engine.ran)
			}
		})
	}
}

// What shares the network of a service is recreated or restarted with it, and
// so is asked before either is stopped.
func TestCommandsAskWhatSharesANetwork(t *testing.T) {
	for _, command := range []string{"up --force-recreate", "restart vpn"} {
		t.Run(command, func(t *testing.T) {
			engine, cfg := newAskedEngine(t)
			engine.statuses["app_vpn"] = &orchestrator.ContainerStatus{State: "running"}
			cfg.Services["vpn"] = &config.Service{Image: "busybox"}
			cfg.Services["web"].NetworkOwner = "vpn"
			if err := config.BindNetworkOwners(cfg); err != nil {
				t.Fatal(err)
			}
			withTestRuntime(t, engine, cfg, func() {
				_, _, err := captureCommand(t, "", func() error {
					return run(append([]string{"--yes", "--quiet"}, strings.Fields(command)...))
				})
				if err == nil || !strings.Contains(err.Error(), `service "web": job "idle" says not now`) {
					t.Fatal(err)
				}
			})
			if len(engine.changes) != 0 || len(engine.removed) != 0 || !slices.Equal(engine.ran, []string{"app_web idle"}) {
				t.Fatal(engine.changes, engine.removed, engine.ran)
			}
		})
	}
}

func TestPlanNamesWhoIsAsked(t *testing.T) {
	engine, cfg := newAskedEngine(t)
	withTestRuntime(t, engine, cfg, func() {
		// A plan with changes ends with an error of its own.
		stdout, _, err := captureCommand(t, "", func() error { return run([]string{"plan"}) })
		if !strings.Contains(stdout, "web is asked before it stops: idle") {
			t.Fatal(err, stdout)
		}
	})
	if len(engine.ran) != 0 || len(engine.changes) != 0 {
		t.Fatal(engine.ran, engine.changes)
	}
}
