package core_test

import (
	"context"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func digestFixture() *config.DillConfig {
	return &config.DillConfig{Name: "app", Engine: "docker",
		Jobs: map[string]*config.Job{"migrate": {Image: "example/migrate:1", Command: []string{"migrate", "up"}, Environment: map[string]string{"A": "1"}, User: "10:10", PullPolicy: "missing", CapDrop: []string{"ALL"}, NoNewPrivileges: true, Attempts: 2}},
		Services: map[string]*config.Service{
			"db":  {Image: "example/db:1"},
			"web": {Image: "example/web:1", Hooks: &config.LifecycleHooks{BeforeDown: []config.Hook{{Job: "migrate"}}}},
		}}
}

// A job without mounts or secrets has the revision, down-hooks digest and
// config hash it had before jobs could have them.
func TestJobDigestsAreUnchangedWithoutStorage(t *testing.T) {
	cfg := digestFixture()
	engine := newJobFake()
	engine.image = "sha256:fixed"
	if err := core.RunJob(context.Background(), engine, "app", cfg, "migrate", false); err != nil {
		t.Fatal(err)
	}
	var revision string
	for _, state := range engine.jobs {
		revision = state.Labels[orchestrator.JobRevisionLabel]
	}
	down, err := config.DownHookDigest(cfg, "web")
	if err != nil {
		t.Fatal(err)
	}
	hash, err := config.ServiceConfigHash("app", "web", cfg.Services["web"])
	if err != nil {
		t.Fatal(err)
	}
	for got, want := range map[string]string{revision: "56e6b9eb6727d62d24efc64718cb54c4972c264f8e67bb063d4a8e88f96f3c9f", down: "d8bdd75bb51e8efc8a488ce4c8a0bd83250872f355a8b3f34223606abd84d630", hash: "189b27055a5721dc4c893d64f4424d7f68417de30e874b3054e1f6e3568f50bb"} {
		if got != want {
			t.Errorf("%s: got %s", want, got)
		}
	}
}
