package core

import (
	"context"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// execLimit is an engine that tells how long a command in web has.
type execLimit struct {
	oneState
	left *time.Duration
}

func (execLimit) InspectConfig(context.Context, string) (*orchestrator.LiveConfig, error) {
	return &orchestrator.LiveConfig{ID: "id", SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": "web"}}, nil
}

func (execLimit) ListStack(context.Context, string) ([]string, error) { return nil, nil }

func (e execLimit) Exec(ctx context.Context, _ string, _ []string, _ string) (orchestrator.ExecResult, error) {
	if until, ok := ctx.Deadline(); ok {
		*e.left = time.Until(until)
	}
	return orchestrator.ExecResult{}, ctx.Err()
}

// What is started after a cancel cannot be canceled again, so its jobs have five
// minutes, whatever the request's limit and their own are.
func TestAfterStartAfterACancelHasALimit(t *testing.T) {
	long := config.GracePeriod(3600)
	cfg := &Config{
		Services: map[string]*config.Service{"web": {Hooks: &config.LifecycleHooks{AfterStart: []string{"warm"}}}},
		Jobs:     map[string]*config.Job{"warm": {RunIn: "web", Command: []string{"warm"}, Timeout: &long}},
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, limit := range []time.Duration{0, time.Hour} {
		var left time.Duration
		a := &Around{Engine: execLimit{oneState{state: "running"}, &left}, Stack: "app", Config: cfg, Limit: limit}
		if err := a.AfterStart(canceled, []string{"web"}); err != nil {
			t.Fatal(err)
		}
		if left <= 4*time.Minute || left > 5*time.Minute {
			t.Errorf("with %s: %s", limit, left)
		}
	}
}
