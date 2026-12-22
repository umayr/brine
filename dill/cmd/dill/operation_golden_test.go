package main

import (
	"context"
	"errors"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// goldenEngine scripts the engine failures behind the shared outcome fixtures.
type goldenEngine struct {
	*fakeEngine
	failStop   string
	readyErr   error
	blockReady bool
}

func (e *goldenEngine) StopService(_ context.Context, id string) error {
	if id == e.failStop {
		return errors.New("ENGINE_SENTINEL")
	}
	return nil
}

func (e *goldenEngine) IsReady(ctx context.Context, _ string, _ bool) (bool, error) {
	if e.blockReady {
		<-ctx.Done()
		return false, ctx.Err()
	}
	return false, e.readyErr
}

// useGoldenRuntime installs the synthetic engine and config for a fixture runtime.
func useGoldenRuntime(t *testing.T, runtime string) {
	t.Helper()
	engine := &goldenEngine{fakeEngine: newFakeEngine()}
	cfg := testConfig()
	switch runtime {
	case "plan-creates-service":
	case "invalid-config":
		cfg.Services["web"].DependsOn = []string{"missing"}
	case "cancelled-evaluation":
		configLoader = func(ctx context.Context, _ string) (*config.DillConfig, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
	case "declined-confirmation":
		engine.statuses["app_web"] = &orchestrator.ContainerStatus{Name: "app_web", State: "exited"}
	case "start-then-cancel-during-readiness":
		engine.blockReady = true
	case "start-then-readiness-error":
		engine.readyErr = errors.New("READINESS_SENTINEL")
	case "second-stop-fails":
		cfg.Services["other"] = &config.Service{Image: "busybox"}
		for _, name := range []string{"web", "other"} {
			engine.statuses["app_"+name] = &orchestrator.ContainerStatus{Name: "app_" + name, State: "running"}
		}
		engine.failStop = "app_other"
	default:
		t.Fatalf("unknown fixture runtime %q", runtime)
	}
	if runtime != "cancelled-evaluation" {
		configLoader = func(context.Context, string) (*config.DillConfig, error) { return cfg, nil }
	}
	engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) { return engine, nil }
}
