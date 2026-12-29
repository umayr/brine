package host

import (
	"context"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

type runningEngine struct {
	enginetest.Empty
	state string
}

func (e runningEngine) ServiceStatus(context.Context, string) (*orchestrator.ContainerStatus, error) {
	return &orchestrator.ContainerStatus{State: e.state}, nil
}

// A service whose network a running one uses is not stopped for its save.
func TestSaveNetworkChecks(t *testing.T) {
	cfg := &config.DillConfig{Services: map[string]*config.Service{"vpn": {}, "app": {NetworkOwner: "vpn"}}}
	for name, test := range map[string]struct {
		state  string
		stops  bool
		failed int
	}{
		"in use":              {"running", true, 1},
		"not in use":          {"exited", true, 0},
		"saved while running": {"running", false, 0},
	} {
		checks, err := networkChecks(context.Background(), runningEngine{state: test.state}, cfg, "app",
			[]savedContainer{{Service: "vpn", Stops: test.stops}})
		if err != nil || len(checks) != test.failed || test.failed > 0 && checks[0].Status != CheckFail {
			t.Errorf("%s: %+v %v", name, checks, err)
		}
	}
}
