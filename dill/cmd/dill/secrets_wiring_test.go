package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

type secretSpy struct {
	*fakeEngine
	mu     sync.Mutex
	events []string
	live   map[string]*orchestrator.LiveConfig

	stopErr map[string]error
}

func newSecretSpy() *secretSpy {
	return &secretSpy{fakeEngine: newFakeEngine(), live: map[string]*orchestrator.LiveConfig{}}
}
func (s *secretSpy) event(e string) { s.mu.Lock(); defer s.mu.Unlock(); s.events = append(s.events, e) }
func (s *secretSpy) PullImage(_ context.Context, image string, _ orchestrator.PullOptions, w io.Writer) error {
	s.event("pull " + image)
	fmt.Fprintln(w, "synthetic-private-sdk-progress")
	return nil
}
func (s *secretSpy) EnsureNetwork(context.Context, string) error { s.event("network"); return nil }
func (s *secretSpy) StartService(_ context.Context, name string, _ *config.Service, _ string, _ orchestrator.StartOptions) (string, error) {
	s.event("create " + name)
	return "created-" + name, nil
}
func (s *secretSpy) StartExisting(_ context.Context, id string) error {
	s.event("start " + id)
	return nil
}
func (s *secretSpy) StopService(_ context.Context, id string) error {
	s.event("stop " + id)
	return s.stopErr[id]
}
func (s *secretSpy) RemoveService(_ context.Context, id string) error {
	s.event("remove " + id)
	return nil
}
func (s *secretSpy) InspectConfig(_ context.Context, name string) (*orchestrator.LiveConfig, error) {
	s.event("inspect " + name)
	if l := s.live[name]; l != nil {
		return l, nil
	}
	return nil, orchestrator.ErrNotFound
}
func (s *secretSpy) ListStack(context.Context, string) ([]string, error) {
	names := []string{}
	for name := range s.live {
		names = append(names, name)
	}
	return names, nil
}
func (s *secretSpy) owned(name, service string) {
	s.live[name] = &orchestrator.LiveConfig{ID: "immutable-" + name, Image: "image", SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "demo", "dill.service": service}}
}
func (s *secretSpy) mutations() []string {
	var out []string
	for _, e := range s.events {
		for _, p := range []string{"pull ", "create ", "network", "start ", "stop ", "remove "} {
			if strings.HasPrefix(e, p) {
				out = append(out, e)
			}
		}
	}
	return out
}
func secretConfig() *config.DillConfig {
	return &config.DillConfig{Name: "demo", Engine: "docker", Secrets: []config.SecretRequirement{{Name: "db"}}, Services: map[string]*config.Service{
		"app":   {Image: "image", DependsOn: []string{"dep"}, PullPolicy: "always"},
		"dep":   {Image: "image", PullPolicy: "missing", Secrets: []config.SecretGrant{{Name: "db", Target: "/run/secrets/db", Mode: 256}}},
		"other": {Image: "image", Secrets: []config.SecretGrant{{Name: "db", Target: "/run/secrets/db", Mode: 256}}},
	}}
}
func secretOptions() commandOptions {
	return commandOptions{ConfigFile: "synthetic.pkl", Engine: "docker", EngineSocket: "/run/synthetic.sock", EngineSocketSet: true, StackName: "demo", Timeout: time.Second, Quiet: true}
}

func TestSecretDirectStartRestartDenyBeforeAnyMutation(t *testing.T) {
	for _, command := range []string{"start", "restart"} {
		for _, marker := range []string{"true", "false", "malformed"} {
			t.Run(command+"/"+marker, func(t *testing.T) {
				s := newSecretSpy()
				s.owned("demo_app", "app")
				s.live["demo_app"].SystemLabels[orchestrator.SecretEnabledLabel] = marker
				c := &config.DillConfig{Name: "demo", Engine: "docker", Services: map[string]*config.Service{"app": {Image: "image"}}}
				withTestRuntime(t, s, c, func() {
					_, _, err := captureCommand(t, "", func() error {
						return run([]string{"-p", "demo", "--engine", "docker", "--engine-socket", "/run/synthetic.sock", command})
					})
					if err != config.ErrSecretUnavailable || len(s.mutations()) != 0 {
						t.Fatalf("marked direct lifecycle mutated: %v %v", err, s.events)
					}
				})
			})
		}
	}
}
func TestSecretCleanupDoesNotRequireAvailabilityOrDeleteSources(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "synthetic-source")
	if err := os.WriteFile(source, []byte("synthetic"), 0400); err != nil {
		t.Fatal(err)
	}
	s := newSecretSpy()
	s.owned("demo_app", "app")
	s.live["demo_app"].SystemLabels[orchestrator.SecretEnabledLabel] = "true"
	oldLoader, oldEngine := configLoader, engineFactory
	defer func() { configLoader, engineFactory = oldLoader, oldEngine }()
	configLoader = func(context.Context, string, bool) (*config.DillConfig, error) {
		return nil, errors.New("missing synthetic recipe")
	}
	engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) { return s, nil }
	_, _, err := captureCommand(t, "", func() error {
		return run([]string{"-p", "demo", "--engine", "docker", "--engine-socket", "/run/synthetic.sock", "down"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatal("external synthetic source deleted")
	}
	if !strings.Contains(strings.Join(s.events, ","), "remove immutable-demo_app") {
		t.Fatalf("cleanup not ownership/ID bound: %v", s.events)
	}
}

func TestDirectLifecycleMarkerSurvivesContainerNameChange(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprint(restart), func(t *testing.T) {
			s := newSecretSpy()
			s.owned("old-custom-name", "app")
			s.live["old-custom-name"].SystemLabels[orchestrator.SecretEnabledLabel] = "true"
			cfg := testConfig()
			cfg.Name = "demo"
			cfg.Services = map[string]*config.Service{"app": {Image: "image", ContainerName: "new-custom-name"}}
			s.owned("new-custom-name", "app")
			withTestRuntime(t, s, cfg, func() {
				_, _, err := captureCommand(t, "", func() error { return runDirectStart(context.Background(), commandOptions{}, []string{"app"}, restart) })
				if err != config.ErrSecretUnavailable || len(s.mutations()) != 0 {
					t.Fatalf("marker/name change bypassed: %v %v", err, s.mutations())
				}
			})
		})
	}
}

func TestOrdinaryRestartStopsOnlyRequestedCurrentContainers(t *testing.T) {
	for _, tc := range []struct {
		name       string
		args, want []string
	}{
		{"subset", []string{"app"}, []string{"stop immutable-current-app"}},
		{"explicit dependencies", []string{"app", "dep"}, []string{"stop immutable-current-app", "stop immutable-demo_dep"}},
		{"no deps", []string{"--no-deps", "app"}, []string{"stop immutable-current-app"}},
		{"full stack", nil, []string{"stop immutable-demo_other", "stop immutable-current-app", "stop immutable-demo_dep", "stop immutable-old-app", "stop immutable-orphan"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSecretSpy()
			cfg := &config.DillConfig{Name: "demo", Engine: "docker", Services: map[string]*config.Service{"app": {Image: "image", ContainerName: "current-app", DependsOn: []string{"dep"}}, "dep": {Image: "image"}, "other": {Image: "image"}}}
			for name, service := range map[string]string{"current-app": "app", "old-app": "app", "demo_dep": "dep", "demo_other": "other", "orphan": "removed"} {
				s.owned(name, service)
				s.statuses[name] = &orchestrator.ContainerStatus{State: "running"}
			}
			withTestRuntime(t, s, cfg, func() {
				_, _, err := captureCommand(t, "", func() error { return runRestart(context.Background(), commandOptions{Timeout: time.Minute}, tc.args) })
				if err != nil {
					t.Fatal(err)
				}
			})
			stops := []string{}
			for _, event := range s.events {
				if strings.HasPrefix(event, "stop ") {
					stops = append(stops, event)
				}
			}
			// want is in stop order: dependents first, then by name.
			if !reflect.DeepEqual(stops, tc.want) {
				t.Fatalf("stop set = %v, want %v", stops, tc.want)
			}
			if tc.name == "subset" {
				for _, name := range []string{"old-app", "demo_dep"} {
					if !strings.Contains(strings.Join(s.events, ","), "inspect "+name) {
						t.Fatal("subset narrowed safety census")
					}
				}
			}
		})
	}
}

func TestOrdinaryRestartRetainsPrerequisiteOfFailedStop(t *testing.T) {
	s := newSecretSpy()
	cfg := &config.DillConfig{Name: "demo", Engine: "docker", Services: map[string]*config.Service{"app": {Image: "image", DependsOn: []string{"dep"}}, "dep": {Image: "image"}}}
	s.owned("demo_app", "app")
	s.owned("demo_dep", "dep")
	s.stopErr = map[string]error{"immutable-demo_app": errors.New("stop denied")}
	withTestRuntime(t, s, cfg, func() {
		_, _, err := captureCommand(t, "", func() error { return runRestart(context.Background(), commandOptions{Timeout: time.Minute}, nil) })
		if err == nil || !strings.Contains(err.Error(), `retaining prerequisite "dep"`) {
			t.Fatalf("got %v", err)
		}
	})
	if got := s.mutations(); !reflect.DeepEqual(got, []string{"stop immutable-demo_app"}) {
		t.Fatalf("mutations=%v", got)
	}
}

// restartSpy fails a start, or cancels as something is stopped.
type restartSpy struct {
	*secretSpy
	startErr map[string]error
	stopping func()
}

func (s *restartSpy) StopService(ctx context.Context, id string) error {
	s.stopping()
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.secretSpy.StopService(ctx, id)
}
func (s *restartSpy) StartExisting(ctx context.Context, id string) error {
	if err := errors.Join(ctx.Err(), s.startErr[id]); err != nil {
		return err
	}
	return s.secretSpy.StartExisting(ctx, id)
}

// Whatever fails or cancels a restart, what it stopped is started again.
func TestRestartStartsWhatItStopped(t *testing.T) {
	for name, tc := range map[string]struct {
		failStart, failStop string
		cancel              bool
		want                []string // the starts, in any order
	}{
		"a start fails": {failStart: "immutable-demo_a", want: []string{"b", "c"}},
		"a stop fails":  {failStop: "immutable-demo_b", want: []string{"a", "b", "c"}},
		"cancelled":     {cancel: true, want: []string{"a"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := &restartSpy{secretSpy: newSecretSpy(), startErr: map[string]error{}, stopping: func() {}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel {
				s.stopping = cancel
			}
			s.startErr[tc.failStart] = errors.New("port is taken")
			s.stopErr = map[string]error{tc.failStop: errors.New("stop denied")}
			cfg := &config.DillConfig{Name: "demo", Engine: "docker", Services: map[string]*config.Service{}}
			for _, service := range []string{"a", "b", "c"} {
				cfg.Services[service] = &config.Service{Image: "image"}
				s.owned("demo_"+service, service)
				s.statuses["demo_"+service] = &orchestrator.ContainerStatus{State: "running"}
			}
			withTestRuntime(t, s, cfg, func() {
				_, _, err := captureCommand(t, "", func() error { return runRestart(ctx, commandOptions{Timeout: time.Minute}, nil) })
				if err == nil {
					t.Fatal("the restart succeeded")
				}
			})
			var starts []string
			for _, event := range s.events {
				if service, ok := strings.CutPrefix(event, "start immutable-demo_"); ok {
					starts = append(starts, service)
				}
			}
			slices.Sort(starts)
			if !slices.Equal(starts, tc.want) {
				t.Fatalf("started %v, want %v: %v", starts, tc.want, s.events)
			}
		})
	}
}
