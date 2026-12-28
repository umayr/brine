package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

type limitedEngine struct {
	*fakeEngine
	started *config.Service
}

func (e *limitedEngine) HostFacts(context.Context) (orchestrator.HostFacts, error) {
	return orchestrator.HostFacts{EngineLimits: config.EngineLimits{Memory: 1 << 30}}, nil
}

func (e *limitedEngine) StartService(_ context.Context, _ string, svc *config.Service, _ string, _ orchestrator.StartOptions) (string, error) {
	e.started = svc
	return "id", nil
}

func TestUpCreatesWithTheHostDefaults(t *testing.T) {
	t.Parallel()
	e := &limitedEngine{fakeEngine: newFakeEngine()}
	cfg := &config.DillConfig{Name: "test", Engine: "docker", Services: map[string]*config.Service{"app": {Image: "app", PullPolicy: "never"}}}
	opts := commandOptions{Quiet: true, Timeout: time.Second, defaults: config.HostDefaults{MemoryPercent: 50, PidsLimit: 20}}
	err := runUpConfig(context.Background(), opts, cfg, nil, false, "", func(context.Context, *config.DillConfig) (orchestrator.Engine, error) { return e, nil })
	if err != nil {
		t.Fatal(err)
	}
	if got := e.started; got.MemLimit == nil || *got.MemLimit != 512<<20 || got.PidsLimit == nil || *got.PidsLimit != 20 {
		t.Fatalf("created with memory=%v processes=%v", got.MemLimit, got.PidsLimit)
	}
}

// Every command that creates containers, or compares them with the recipe, takes
// the same defaults.
func TestCommandsTakeTheHostDefaultFlags(t *testing.T) {
	t.Parallel()
	for name, command := range map[string]func(context.Context, commandOptions, []string) error{
		"up": runUp, "plan": runPlan, "job": runJob, "down": runDown, "teardown": runTeardown,
	} {
		err := command(context.Background(), commandOptions{}, []string{"--default-memory-percent=50", "--default-pids-limit=20", "--default-log-size=1m", "--default-log-files=2", "--unknown"})
		if err == nil || !strings.Contains(err.Error(), "-unknown") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
