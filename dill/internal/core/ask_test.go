package core

import (
	"context"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

// oneState is an engine with one container of web, in a state.
type oneState struct {
	enginetest.Empty
	state string
}

func (oneState) InspectConfig(context.Context, string) (*orchestrator.LiveConfig, error) {
	return &orchestrator.LiveConfig{ID: "id", RestartPolicy: "always", SystemLabels: map[string]string{"dill.service": "web"}}, nil
}

func (e oneState) ServiceStatus(context.Context, string) (*orchestrator.ContainerStatus, error) {
	return &orchestrator.ContainerStatus{State: e.state}, nil
}

// Only a container that runs or is paused may be in use. One between two
// crashes, as a Podman one stopped with a restart pending, is not asked about.
func TestAskedStates(t *testing.T) {
	cfg := &Config{
		Services: map[string]*config.Service{"web": {Restart: "always", Hooks: &config.LifecycleHooks{CanStop: []string{"idle"}}}},
		Jobs:     map[string]*config.Job{"idle": {RunIn: "web", Command: []string{"idle"}}},
	}
	for state, want := range map[string]bool{
		"running": true, "paused": true,
		"restarting": false, "stopped": false, "stopping": false, "exited": false, "created": false,
	} {
		got, err := (&Asker{Engine: oneState{state: state}, Stack: "app", Config: cfg}).Asked(context.Background(), []string{"app_web"})
		if err != nil || (len(got) == 1) != want {
			t.Errorf("%s: %v %v", state, got, err)
		}
	}
}
