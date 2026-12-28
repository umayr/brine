package dag

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

// probeEngine records calls; any engine method it does not define panics, so a
// failed preflight that touched a container or network would fail the test.
type probeEngine struct {
	enginetest.Empty
	mu                sync.Mutex // probes run side by side
	calls             []string
	pullErr, probeErr error
}

func (e *probeEngine) RemoveProbes(context.Context, string) error {
	e.calls = append(e.calls, "cleanup")
	return nil
}
func (e *probeEngine) ImageExists(context.Context, string, string) (bool, error) { return false, nil }
func (e *probeEngine) PullImage(_ context.Context, image string, _ orchestrator.PullOptions, _ io.Writer) error {
	e.calls = append(e.calls, "pull "+image)
	return e.pullErr
}
func (e *probeEngine) ProbeService(_ context.Context, name string, _ *config.Service, _ string, _ orchestrator.StartOptions) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, "probe "+name)
	return e.probeErr
}

// Nothing is there yet, so nothing is carried over.
func (e *probeEngine) InspectConfig(context.Context, string) (*orchestrator.LiveConfig, error) {
	return nil, orchestrator.ErrNotFound
}

func (e *probeEngine) ImageHealthTest(context.Context, string) ([]string, error) { return nil, nil }

// The health check is cheaper than a probe, so it refuses first.
func TestPreflightRefusesMissingHealthCheckBeforeProbing(t *testing.T) {
	t.Parallel()
	g, err := Build(map[string]*config.Service{
		"app": {Image: "app", PullPolicy: "never", DependsOn: []string{"db"}, Conditions: map[string]config.DependencyCondition{"db": config.Healthy}},
		"db":  {Image: "db", PullPolicy: "never"},
	})
	if err != nil {
		t.Fatal(err)
	}
	e := &probeEngine{}
	err = g.Preflight(context.Background(), Options{Engine: e, Stack: "stack", Timeout: time.Second})
	if err == nil || !slices.Equal(e.calls, []string{"cleanup"}) {
		t.Fatalf("err=%v calls=%v", err, e.calls)
	}
}

func TestRunProbesBeforeAnyChange(t *testing.T) {
	t.Parallel()
	services := map[string]*config.Service{
		"app": {Image: "app", PullPolicy: "missing", DependsOn: []string{"db"}},
		"db":  {Image: "db", PullPolicy: "never"},
		// Unchanged services are neither pulled nor probed.
		"same": {Image: "same", PullPolicy: "missing"},
	}
	actions := map[string]Action{"app": ActionRecreate, "db": ActionCreate, "same": ActionNoop}
	failure := errors.New("rejected")
	for name, tc := range map[string]struct {
		engine *probeEngine
		want   []string
	}{
		"probe": {&probeEngine{probeErr: failure}, []string{"cleanup", "pull app", "probe app", "probe db"}},
		"pull":  {&probeEngine{pullErr: failure}, []string{"cleanup", "pull app"}},
	} {
		t.Run(name, func(t *testing.T) {
			g, err := Build(services)
			if err != nil {
				t.Fatal(err)
			}
			err = g.Run(context.Background(), Options{Engine: tc.engine, Stack: "stack", Timeout: time.Second, Actions: actions})
			slices.Sort(tc.engine.calls[min(2, len(tc.engine.calls)):]) // probes, side by side
			if !errors.Is(err, failure) || !slices.Equal(tc.engine.calls, tc.want) {
				t.Fatalf("err=%v calls=%v", err, tc.engine.calls)
			}
		})
	}
}
