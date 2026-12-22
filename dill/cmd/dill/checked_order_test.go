package main

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
	"github.com/umayr/brine/dill/internal/prepared"
)

// orderEngine records every mutation in call order. Stops of ids in failStop fail.
type orderEngine struct {
	*ownershipEngine
	failStop map[string]bool
}

func (e *orderEngine) StopService(ctx context.Context, id string) error {
	if err := e.ownershipEngine.StopService(ctx, id); err != nil {
		return err
	}
	if e.failStop[id] {
		return errors.New("stop denied")
	}
	return nil
}
func (e *orderEngine) StartService(_ context.Context, name string, _ *config.Service, _ string) (string, error) {
	e.mutations = append(e.mutations, "create:"+name)
	return "new-" + name, nil
}
func (e *orderEngine) RemoveNetwork(context.Context, string) error {
	e.mutations = append(e.mutations, "network-removed")
	return nil
}

func chainServices() map[string]*config.Service {
	return map[string]*config.Service{
		"app": {Image: "image", PullPolicy: "never", DependsOn: []string{"mid"}},
		"mid": {Image: "image", PullPolicy: "never", DependsOn: []string{"db"}},
		"db":  {Image: "image", PullPolicy: "never"},
	}
}

// chainFixture compares a stack of app -> mid -> db plus an owned container
// whose service has no node in the config. The capture lists them backwards.
func chainFixture(action string) (*config.DillConfig, *orderEngine, commandOptions) {
	cfg := &config.DillConfig{Name: "app", Engine: "docker", Services: chainServices()}
	live := map[string]*orchestrator.LiveConfig{}
	stop := map[string]string{}
	ids := map[string]string{}
	var resources []orchestrator.OwnedResource
	for _, service := range []string{"db", "gone", "mid", "app"} {
		name, id := "app_"+service, "id-"+service
		live[name] = &orchestrator.LiveConfig{ID: id, SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": service}}
		stop[name] = id
		if service != "gone" {
			ids[service] = id
		}
		resources = append(resources, orchestrator.OwnedResource{Name: name, Service: service, ID: id})
	}
	e := &orderEngine{ownershipEngine: &ownershipEngine{fakeEngine: newFakeEngine(), live: live}, failStop: map[string]bool{}}
	changes := []plan.Change{{Service: "app", Kind: plan.KindNoop}, {Service: "mid", Kind: plan.KindNoop}, {Service: "db", Kind: plan.KindNoop}}
	capture := &namedCapture{operation: action, stack: "app", compared: true, serviceIDs: ids, stopIDs: stop, upPlan: &plan.Plan{Changes: changes}, removal: &orchestrator.RemovalIntent{Stack: "app", Resources: resources}}
	state := &operationState{config: cfg, recorder: &operation.Recorder{}, named: capture, ctx: context.Background()}
	return cfg, e, commandOptions{operation: state, Quiet: true, Timeout: time.Second, EngineSocket: "/synthetic-only.sock", EngineSocketSet: true}
}

func TestCheckedOperationsFollowDependencyOrder(t *testing.T) {
	// The same members are acted on in every case; only the sequence differs.
	for _, tc := range []struct {
		action string
		want   []string
	}{
		{"up", []string{"network", "start:id-db", "start:id-mid", "start:id-app"}},
		{"start", []string{"network", "start:id-db", "start:id-mid", "start:id-app"}},
		{"stop", []string{"stop:id-app", "stop:id-mid", "stop:id-db", "stop:id-gone"}},
		{"restart", []string{"stop:id-app", "stop:id-mid", "stop:id-db", "network", "start:id-db", "start:id-mid", "start:id-app"}},
		{"down", []string{"stop:id-app", "remove:id-app", "stop:id-mid", "remove:id-mid", "stop:id-db", "remove:id-db", "stop:id-gone", "remove:id-gone", "network-removed"}},
		{"managed down", []string{"stop:id-app", "remove:id-app", "stop:id-mid", "remove:id-mid", "stop:id-db", "remove:id-db", "stop:id-gone", "remove:id-gone"}},
	} {
		t.Run(tc.action, func(t *testing.T) {
			action := strings.TrimPrefix(tc.action, "managed ")
			cfg, e, opts := chainFixture(action)
			if tc.action == "managed down" {
				opts.operation.managed = &operation.ManagedExpectation{Mode: "remove"}
			}
			if action == "stop" || action == "down" {
				// Stop and removal act on the captured set, which includes the orphan.
			} else {
				delete(opts.operation.named.serviceIDs, "gone")
			}
			var err error
			withTestRuntime(t, e, cfg, func() {
				switch action {
				case "up":
					err = runUpConfig(context.Background(), opts, cfg, nil, false, "", func(context.Context, *config.DillConfig) (orchestrator.Engine, error) { return e, nil })
				case "start":
					err = runStart(context.Background(), opts, nil)
				case "stop":
					err = runStop(context.Background(), opts, nil)
				case "restart":
					err = runRestart(context.Background(), opts, nil)
				case "down":
					err = runDown(context.Background(), opts, nil)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(e.mutations, tc.want) {
				t.Fatalf("mutations = %v\nwant       %v", e.mutations, tc.want)
			}
		})
	}
}

func TestCheckedStopAndDownRetainPrerequisitesOfAFailure(t *testing.T) {
	for _, action := range []string{"stop", "down", "managed down"} {
		t.Run(action, func(t *testing.T) {
			cfg, e, opts := chainFixture(strings.TrimPrefix(action, "managed "))
			if action == "managed down" {
				opts.operation.managed = &operation.ManagedExpectation{Mode: "remove"}
			}
			e.failStop["id-app"] = true
			var err error
			withTestRuntime(t, e, cfg, func() {
				if action == "stop" {
					err = runStop(context.Background(), opts, nil)
				} else {
					err = runDown(context.Background(), opts, nil)
				}
			})
			if err == nil || !strings.Contains(err.Error(), `retaining prerequisite "mid"`) {
				t.Fatalf("got %v", err)
			}
			for _, m := range e.mutations {
				if strings.Contains(m, "id-mid") || strings.Contains(m, "id-db") {
					t.Fatalf("prerequisite acted on after its dependent failed: %v", e.mutations)
				}
			}
			if e.mutations[0] != "stop:id-app" {
				t.Fatalf("mutations = %v", e.mutations)
			}
		})
	}
}

func savedChain() prepared.BoundUpdate {
	var replacements []prepared.Replacement
	for _, service := range []string{"app", "db", "mid"} { // saved order is by name
		replacements = append(replacements, prepared.Replacement{Service: service, ContainerName: "app_" + service, OldID: "id-" + service})
	}
	return prepared.BoundUpdate{Stack: "app", Replacements: replacements}
}

func TestSavedUpdateReplaysDependentsFirstThenPrerequisitesFirst(t *testing.T) {
	cfg, e, _ := chainFixture("up")
	services := cfg.Services
	ids, started := replaceInOrder(context.Background(), e, services, savedChain())
	want := []string{"stop:id-app", "remove:id-app", "stop:id-mid", "remove:id-mid", "stop:id-db", "remove:id-db", "create:db", "create:mid", "create:app"}
	if !reflect.DeepEqual(e.mutations, want) || started != 3 {
		t.Fatalf("mutations = %v started=%d", e.mutations, started)
	}
	// New IDs stay indexed by the saved replacement order the receipt verifies.
	if !reflect.DeepEqual(ids, []string{"new-app", "new-db", "new-mid"}) {
		t.Fatalf("ids = %v", ids)
	}
}

func TestSavedUpdateReplayStopsAtFirstFailureOrIdentityChange(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*orderEngine)
		want   []string
	}{
		{"stop failure", func(e *orderEngine) { e.failStop["id-mid"] = true }, []string{"stop:id-app", "remove:id-app", "stop:id-mid"}},
		{"stale second replacement, no stop or remove", func(e *orderEngine) { e.live["app_mid"].ID = "other" }, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, e, _ := chainFixture("up")
			tc.mutate(e)
			_, started := replaceInOrder(context.Background(), e, cfg.Services, savedChain())
			if len(e.mutations) != len(tc.want) || (len(tc.want) > 0 && !reflect.DeepEqual(e.mutations, tc.want)) || started != 0 {
				t.Fatalf("mutations = %v started=%d", e.mutations, started)
			}
		})
	}
}

func TestSavedUpdateReplayOrdersOnlyTheSavedSet(t *testing.T) {
	cfg, e, _ := chainFixture("up")
	saved := savedChain()
	saved.Replacements = []prepared.Replacement{saved.Replacements[0], saved.Replacements[2]} // app, mid; db untouched
	_, started := replaceInOrder(context.Background(), e, cfg.Services, saved)
	want := []string{"stop:id-app", "remove:id-app", "stop:id-mid", "remove:id-mid", "create:mid", "create:app"}
	if !reflect.DeepEqual(e.mutations, want) || started != 2 {
		t.Fatalf("mutations = %v started=%d", e.mutations, started)
	}
}

func TestSavedUpdateReplayRejectsCycleBeforeMutation(t *testing.T) {
	cfg, e, _ := chainFixture("up")
	cfg.Services["db"].DependsOn = []string{"app"}
	_, started := replaceInOrder(context.Background(), e, cfg.Services, savedChain())
	if started != 0 || len(e.mutations) != 0 {
		t.Fatalf("mutations = %v", e.mutations)
	}
}
