package dag

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

// healthEngine records mutations and readiness calls. "db" becomes healthy only
// once release is closed.
type healthEngine struct {
	enginetest.Empty
	imageTest, liveTest []string
	release             chan struct{}

	mu       sync.Mutex
	calls    []string
	observed map[bool]bool // IsReady hasHealthCheck values seen for "db"
	started  chan string
}

func newHealthEngine() *healthEngine {
	return &healthEngine{release: make(chan struct{}), observed: map[bool]bool{}, started: make(chan string, 8)}
}

func (e *healthEngine) record(call string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, call)
}
func (e *healthEngine) ImageExists(context.Context, string, string) (bool, error) { return false, nil }
func (e *healthEngine) PullImage(_ context.Context, image string, _ orchestrator.PullOptions, _ io.Writer) error {
	e.record("pull " + image)
	return nil
}
func (e *healthEngine) ImageHealthTest(context.Context, string) ([]string, error) {
	return e.imageTest, nil
}
func (e *healthEngine) InspectConfig(_ context.Context, name string) (*orchestrator.LiveConfig, error) {
	return &orchestrator.LiveConfig{ID: name, HealthTest: e.liveTest, SystemLabels: map[string]string{
		"dill.managed": "true", "dill.stack": "s", "dill.service": strings.TrimPrefix(name, "s_"),
	}}, nil
}
func (e *healthEngine) EnsureNetwork(context.Context, string) error {
	e.record("network")
	return nil
}
func (e *healthEngine) StartService(_ context.Context, name string, _ *config.Service, _ string, _ orchestrator.StartOptions) (string, error) {
	e.record("start " + name)
	e.started <- name
	return name, nil
}
func (e *healthEngine) StartExisting(_ context.Context, id string) error {
	e.record("start " + id)
	e.started <- strings.TrimPrefix(id, "s_")
	return nil
}
func (e *healthEngine) IsReady(ctx context.Context, id string, hasHealthCheck bool) (bool, error) {
	if strings.TrimPrefix(id, "s_") != "db" {
		return true, nil
	}
	e.mu.Lock()
	e.observed[hasHealthCheck] = true
	e.mu.Unlock()
	if !hasHealthCheck {
		return true, nil
	}
	select {
	case <-e.release:
		return true, nil
	default:
		return false, ctx.Err()
	}
}
func healthServices(declared *config.HealthCheck) map[string]*config.Service {
	return map[string]*config.Service{
		"db":    {Image: "db", HealthCheck: declared},
		"app":   {Image: "app", DependsOn: []string{"db"}, Conditions: map[string]config.DependencyCondition{"db": config.Healthy}},
		"other": {Image: "other", DependsOn: []string{"db"}},
	}
}

func runHealth(t *testing.T, e *healthEngine, services map[string]*config.Service, actions map[string]Action) <-chan error {
	t.Helper()
	g, err := Build(services)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- g.Run(context.Background(), Options{Engine: e, Stack: "s", Timeout: 5 * time.Second, Actions: actions})
	}()
	return done
}

func waitStarted(t *testing.T, e *healthEngine, want string) {
	t.Helper()
	for {
		select {
		case got := <-e.started:
			if got == want {
				return
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s did not start", want)
		}
	}
}

func TestImageHealthCheckGatesHealthyEdgeOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		actions map[string]Action
		engine  func(*healthEngine)
	}{
		{"new container uses image", nil, func(e *healthEngine) { e.imageTest = []string{"CMD-SHELL", "true"} }},
		{"existing container uses its own check", map[string]Action{"db": ActionStart}, func(e *healthEngine) { e.liveTest = []string{"CMD", "true"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newHealthEngine()
			tc.engine(e)
			done := runHealth(t, e, healthServices(nil), tc.actions)
			// The default "ready" dependent releases on running alone.
			waitStarted(t, e, "other")
			if slices.Contains(e.snapshot(), "start app") {
				t.Fatal("healthy dependent started before health")
			}
			close(e.release)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(e.snapshot(), "start app") || !e.observed[true] {
				t.Fatalf("healthy dependent did not wait for health: %v %v", e.snapshot(), e.observed)
			}
		})
	}
}

func TestMissingImageHealthCheckFailsBeforeMutation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		test    []string
		actions map[string]Action
	}{
		{"absent", nil, nil},
		{"none", []string{"NONE"}, map[string]Action{"db": ActionRecreate}},
		{"existing container without check", nil, map[string]Action{"db": ActionNoop}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newHealthEngine()
			e.imageTest = tc.test
			err := <-runHealth(t, e, healthServices(nil), tc.actions)
			if err == nil || !strings.Contains(err.Error(), `service "db"`) || !strings.Contains(err.Error(), "HEALTHCHECK") {
				t.Fatalf("err = %v", err)
			}
			for _, call := range e.snapshot() {
				if !strings.HasPrefix(call, "pull ") {
					t.Fatalf("mutated before refusing: %v", e.snapshot())
				}
			}
		})
	}
}

func TestDeclaredHealthCheckOverridesImage(t *testing.T) {
	t.Parallel()
	e := newHealthEngine()
	e.imageTest = []string{"NONE"}
	close(e.release)
	declared := &config.HealthCheck{Test: json.RawMessage(`["CMD","true"]`)}
	if err := <-runHealth(t, e, healthServices(declared), nil); err != nil {
		t.Fatal(err)
	}
	if e.observed[false] {
		t.Fatal("declared check must gate every dependent")
	}
}

func TestNoTestIsReadyWhenRunning(t *testing.T) {
	t.Parallel()
	e := newHealthEngine() // never released: waiting for health would time out
	services := healthServices(&config.HealthCheck{Test: json.RawMessage(`["NONE"]`)})
	delete(services, "app") // "healthy" edges to NoTest are rejected at load
	if err := <-runHealth(t, e, services, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(e.snapshot(), "start other") || e.observed[true] {
		t.Fatalf("NoTest waited for health: %v %v", e.snapshot(), e.observed)
	}
}

func (e *healthEngine) snapshot() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.calls)
}

func (*healthEngine) ProbeService(context.Context, string, *config.Service, string, orchestrator.StartOptions) error {
	return nil
}
func (*healthEngine) RemoveProbes(context.Context, string) error { return nil }
