package core_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
	"github.com/umayr/brine/dill/internal/plan"
)

type planSource struct {
	enginetest.Empty
	calls int
	live  *orchestrator.LiveConfig
	list  []string
}

func (s *planSource) InspectConfig(_ context.Context, name string) (*orchestrator.LiveConfig, error) {
	s.calls++
	if name == "old" {
		return &orchestrator.LiveConfig{SystemLabels: map[string]string{
			"dill.managed": "true", "dill.stack": "demo", "dill.service": "retired",
		}}, nil
	}
	if s.live == nil {
		return nil, orchestrator.ErrNotFound
	}
	return s.live, nil
}
func (s *planSource) LocalImageID(context.Context, string, string) (string, error) {
	s.calls++
	return "", nil
}
func (s *planSource) ListStack(context.Context, string) ([]string, error) {
	s.calls++
	return s.list, nil
}

func TestPublicPlanningConsumer(t *testing.T) {
	cfg := &core.Config{Services: map[string]*config.Service{"web": {Image: "example"}}}
	src := &planSource{list: []string{"old"}}
	got, err := core.ComputePlan(context.Background(), cfg, src, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Changes) != 2 || got.Changes[0].Service != "old" || got.Changes[0].Kind != plan.KindRemove || got.Changes[1].Service != "web" || got.Changes[1].Kind != plan.KindCreate {
		t.Fatalf("unexpected plan: %#v", got)
	}
}
func TestPlanningRejectsSecretsAndInvalidConfigBeforeEngine(t *testing.T) {
	src := &planSource{}
	cfg := &core.Config{Services: map[string]*config.Service{"web": {Secrets: []config.SecretGrant{{Name: "credential"}}}}}
	if _, err := core.ComputePlan(context.Background(), cfg, src, "demo"); !errors.Is(err, core.ErrSecretPlanningUnsupported) {
		t.Fatalf("unexpected error: %v", err)
	}
	cfg.Services["web"].Secrets = nil
	cfg.Secrets = []config.SecretRequirement{{Name: "credential"}}
	if _, err := core.ComputePlan(context.Background(), cfg, src, "demo"); !errors.Is(err, core.ErrSecretPlanningUnsupported) {
		t.Fatalf("requirement without grant: %v", err)
	}
	cfg.Secrets = nil
	cfg.Services["web"].Labels = map[string]string{"dill.managed": "true"}
	if _, err := core.ComputePlan(context.Background(), cfg, src, "demo"); err == nil {
		t.Fatal("expected invalid config")
	}
	if src.calls != 0 {
		t.Fatalf("engine accessed %d times", src.calls)
	}
}
func TestPlanningChecksOwnership(t *testing.T) {
	cfg := &core.Config{Services: map[string]*config.Service{"web": {Image: "example"}}}
	src := &planSource{live: &orchestrator.LiveConfig{}}
	if _, err := core.ComputePlan(context.Background(), cfg, src, "demo"); err == nil {
		t.Fatal("expected ownership failure")
	}
}

// Restart turns a service that would be left as it is into a restart, and
// leaves one that is created, or that is not there, alone.
func TestDeployRestartLeavesCreatedServicesAlone(t *testing.T) {
	cfg := &core.Config{Name: "stack", Engine: "docker", Services: map[string]*config.Service{"web": {Image: "web"}, "db": {Image: "db"}}}
	var got *core.Plan
	err := core.Deploy(context.Background(), cfg, core.DeployOptions{
		Stack: "stack", DryRun: true, Timeout: time.Second,
		Replacement: core.Replacement{Restart: map[string]string{"web": "bound file changed", "absent": "bound file changed"}},
		Observer:    core.Observer{Planned: func(p *core.Plan) { got = p }},
		Open:        func(context.Context, *core.Config) (core.DeployEngine, error) { return &deployFake{}, nil },
	})
	if err != nil || got == nil {
		t.Fatal(err, got)
	}
	for _, c := range got.Changes {
		if c.Kind != plan.KindCreate {
			t.Errorf("%s is %v, want create", c.Service, c.Kind)
		}
		for _, d := range c.Diffs {
			if d.Field == "reason" {
				t.Errorf("%s has a restart reason", c.Service)
			}
		}
	}
}
