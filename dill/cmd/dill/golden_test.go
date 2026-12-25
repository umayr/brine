package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/golden"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// cliGoldenEngine is a synthetic target holding one container per plan action.
type cliGoldenEngine struct {
	*fakeEngine
	live    map[string]*orchestrator.LiveConfig
	listed  []string
	inspect map[string]*orchestrator.ContainerStatus
}

func (e *cliGoldenEngine) InspectConfig(_ context.Context, name string) (*orchestrator.LiveConfig, error) {
	if live, ok := e.live[name]; ok {
		return live, nil
	}
	return nil, orchestrator.ErrNotFound
}
func (e *cliGoldenEngine) ListStack(context.Context, string) ([]string, error) { return e.listed, nil }
func (e *cliGoldenEngine) ServiceStatus(_ context.Context, name string) (*orchestrator.ContainerStatus, error) {
	if status, ok := e.inspect[name]; ok {
		return status, nil
	}
	return nil, errors.New("synthetic inspection failure")
}
func (*cliGoldenEngine) PlanVolume(_ context.Context, name, _ string, _ config.VolumeDeclaration) (string, error) {
	return "create managed", nil
}
func (*cliGoldenEngine) PlanNetwork(context.Context, string, config.ResolvedNetwork) (string, error) {
	return "reuse external", nil
}

func goldenLive(service, image string) *orchestrator.LiveConfig {
	return &orchestrator.LiveConfig{ID: "app_" + service, Image: image,
		SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": service}}
}

func rawJSON(values ...string) (out []json.RawMessage) {
	for _, v := range values {
		out = append(out, json.RawMessage(v))
	}
	return out
}

// goldenPlanConfig yields create, recreate, restart, noop and (for the listed
// orphan) remove changes, with volume, network and hook steps.
func goldenPlanConfig() *config.DillConfig {
	return &config.DillConfig{Name: "app", Engine: "docker",
		Volumes:  map[string]config.VolumeDeclaration{"data": {Ownership: config.VolumeManaged, Labels: map[string]string{"purpose": "data"}}},
		Networks: []config.NetworkDeclaration{{Name: "edge", Ownership: config.NetworkExternal}},
		Jobs: map[string]*config.Job{
			"migrate": {Image: "example/migrate:1", Command: []string{"true"}},
			"seed":    {Image: "example/seed:1", Command: []string{"true"}, Trigger: "manual"},
		},
		Services: map[string]*config.Service{
			"db": {Image: "example/db:2", Environment: map[string]string{"PASSWORD": "PLAN_SENTINEL_NEW"},
				Mounts: rawJSON(`{"type":"volume","volume":"data","target":"/var/lib/db"}`),
				Hooks:  &config.LifecycleHooks{BeforeUp: []config.Hook{{Job: "migrate"}, {Job: "seed"}}}},
			"api": {Image: "example/api:1", DependsOn: []string{"db"},
				Policies: map[string]config.DependencyPolicy{"db": {OnReplace: "restart"}}},
			"web":    {Image: "example/web:1", Networks: []config.NetworkAttachment{{Network: "edge"}}},
			"worker": {Image: "example/worker:1"},
		},
	}
}

func TestCLIGoldens(t *testing.T) {
	set := golden.Open(t, "cli")
	run := func(name string, engine orchestrator.Engine, cfg *config.DillConfig, loadErr error, args ...string) {
		t.Helper()
		withTestRuntime(t, engine, cfg, func() {
			if loadErr != nil {
				configLoader = func(context.Context, string, bool) (*config.DillConfig, error) { return nil, loadErr }
			}
			// The exit code of each case is pinned by the exit contract tests.
			out, _, _ := captureCommand(t, "", func() error { return run(args) })
			set.Check(name, []byte(out))
		})
	}

	cfg := goldenPlanConfig()
	if err := errors.Join(config.BindVolumes(cfg), config.BindNetworks(cfg)); err != nil {
		t.Fatal(err)
	}
	engine := &cliGoldenEngine{fakeEngine: newFakeEngine(), listed: []string{"app_legacy"}, live: map[string]*orchestrator.LiveConfig{
		"app_db":     goldenLive("db", "example/db:1"),
		"app_api":    goldenLive("api", "example/api:1"),
		"app_web":    goldenLive("web", "example/web:1"),
		"app_legacy": goldenLive("legacy", "example/legacy:1"),
	}}
	engine.live["app_db"].Env = map[string]string{"PASSWORD": "PLAN_SENTINEL_OLD"}
	run("plan-changes.json", engine, cfg, nil, "plan", "--format", "json", "--prune")
	// Without --prune the orphan is named beside the changes, not among them.
	run("plan-orphans.json", engine, cfg, nil, "plan", "--format", "json")
	run("plan-orphans.txt", engine, cfg, nil, "plan")

	unchanged := &config.DillConfig{Name: "app", Engine: "docker", Services: map[string]*config.Service{"web": {Image: "example/web:1"}}}
	idle := &cliGoldenEngine{fakeEngine: newFakeEngine(), live: map[string]*orchestrator.LiveConfig{"app_web": goldenLive("web", "example/web:1")}}
	run("plan-unchanged.json", idle, unchanged, nil, "plan", "--format", "json")

	invalid := &config.InvalidError{Err: errors.New(`service "web": synthetic invalid setting`)}
	evaluator := &config.EvaluatorError{Err: errors.New("synthetic evaluation failure")}
	for _, failure := range []struct {
		kind string
		err  error
	}{{"invalid-input", invalid}, {"evaluator-failure", evaluator}, {"operational-failure", errors.New("synthetic operational failure")}} {
		run("plan-"+failure.kind+".json", idle, unchanged, failure.err, "plan", "--format", "json")
		run("validate-"+failure.kind+".json", idle, unchanged, failure.err, "validate", "--format", "json")
	}
	run("validate-valid.json", idle, unchanged, nil, "validate", "--format", "json")

	// --all appends the missing services, cache and db, in name order.
	status := &cliGoldenEngine{fakeEngine: newFakeEngine(), listed: []string{"app_web", "app_worker"}, inspect: map[string]*orchestrator.ContainerStatus{
		"app_web": {Name: "app_web", ID: "0123456789ab", State: "running", Status: "Up 5 minutes (healthy)", Image: "example/web:1", Ports: []string{"0.0.0.0:8080->80/tcp"}},
	}}
	listed := &config.DillConfig{Name: "app", Engine: "docker", Services: map[string]*config.Service{"web": {Image: "example/web:1"}, "db": {Image: "example/db:1"}, "cache": {Image: "example/cache:1"}}}
	run("ps.json", status, listed, nil, "ps", "--format", "json", "--all")
	run("ps-empty.json", idle, unchanged, nil, "ps", "--format", "json")
}
