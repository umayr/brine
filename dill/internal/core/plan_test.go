package core_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

type planSource struct {
	enginetest.Empty
	calls int
	live  *core.LiveConfig
	list  []string
}

func (s *planSource) InspectConfig(_ context.Context, name string) (*core.LiveConfig, error) {
	s.calls++
	if name == "old" {
		return &core.LiveConfig{SystemLabels: map[string]string{
			"dill.managed": "true", "dill.stack": "demo", "dill.service": "retired",
		}}, nil
	}
	if s.live == nil {
		return nil, core.ErrNotFound
	}
	return s.live, nil
}
func (s *planSource) LocalImageID(context.Context, string) (string, error) { s.calls++; return "", nil }
func (s *planSource) ListStack(context.Context, string) ([]string, error) {
	s.calls++
	return s.list, nil
}

func TestPublicPlanningConsumer(t *testing.T) {
	cfg := &core.Config{Services: map[string]*core.Service{"web": {Image: "example"}}}
	src := &planSource{list: []string{"old"}}
	got, err := core.ComputePlan(context.Background(), cfg, src, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Changes) != 2 || got.Changes[0].Service != "old" || got.Changes[0].Kind != core.Remove || got.Changes[1].Service != "web" || got.Changes[1].Kind != core.Create {
		t.Fatalf("unexpected plan: %#v", got)
	}
}
func TestPlanningRejectsSecretsAndInvalidConfigBeforeEngine(t *testing.T) {
	src := &planSource{}
	cfg := &core.Config{Services: map[string]*core.Service{"web": {Secrets: []core.SecretGrant{{Name: "credential"}}}}}
	if _, err := core.ComputePlan(context.Background(), cfg, src, "demo"); !errors.Is(err, core.ErrSecretPlanningUnsupported) {
		t.Fatalf("unexpected error: %v", err)
	}
	cfg.Services["web"].Secrets = nil
	cfg.Secrets = []core.SecretRequirement{{Name: "credential"}}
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
	cfg := &core.Config{Services: map[string]*core.Service{"web": {Image: "example"}}}
	src := &planSource{live: &core.LiveConfig{}}
	if _, err := core.ComputePlan(context.Background(), cfg, src, "demo"); err == nil {
		t.Fatal("expected ownership failure")
	}
}
func TestPlanEngineRequiresEndpoint(t *testing.T) {
	if _, err := core.OpenPlanEngine(context.Background(), "docker", ""); err == nil {
		t.Fatal("expected explicit endpoint requirement")
	}
}

// Restart turns a service that would be left as it is into a restart, and
// leaves one that is created, or that is not there, alone.
func TestDeployRestartLeavesCreatedServicesAlone(t *testing.T) {
	cfg := &core.Config{Name: "stack", Engine: "docker", Services: map[string]*core.Service{"web": {Image: "web"}, "db": {Image: "db"}}}
	var got *core.Plan
	err := core.Deploy(context.Background(), cfg, core.DeployOptions{
		Stack: "stack", DryRun: true, Timeout: time.Second,
		Restart: map[string]string{"web": "bound file changed", "absent": "bound file changed"},
		Planned: func(p *core.Plan) { got = p },
		Open:    func(context.Context, *core.Config) (core.DeployEngine, error) { return &deployFake{}, nil },
	})
	if err != nil || got == nil {
		t.Fatal(err, got)
	}
	for _, c := range got.Changes {
		if c.Kind != core.Create {
			t.Errorf("%s is %v, want create", c.Service, c.Kind)
		}
		for _, d := range c.Diffs {
			if d.Field == "reason" {
				t.Errorf("%s has a restart reason", c.Service)
			}
		}
	}
}
