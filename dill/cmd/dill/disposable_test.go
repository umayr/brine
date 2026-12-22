package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

type disposableUpEngine struct {
	*preMutationEngine
	facts   []orchestrator.PreviewResource
	failure error
}

func (e *disposableUpEngine) EnforceDisposableVolumes() error { return nil }
func (e *disposableUpEngine) DisposableImage(context.Context, string) (string, []string, error) {
	return "prepared-image", nil, nil
}
func (e *disposableUpEngine) PreviewResources(context.Context, string, []string) ([]orchestrator.PreviewResource, error) {
	return e.facts, e.failure
}
func disposableConfig() *config.DillConfig {
	cfg := &config.DillConfig{Name: "test", Engine: "docker", Services: map[string]*config.Service{"app": {Image: "synthetic", PullPolicy: "never"}}}
	mountDataVolume(cfg, "app")
	return cfg
}
func newDisposableUpEngine() *disposableUpEngine {
	return &disposableUpEngine{preMutationEngine: &preMutationEngine{recordingUpEngine: &recordingUpEngine{fakeEngine: newFakeEngine()}, live: map[string]*orchestrator.LiveConfig{"test_orphan": ownedPreMutationOrphan()}}, facts: []orchestrator.PreviewResource{{Kind: "network", Name: "test"}, {Kind: "volume", Name: "test_data"}}}
}

func TestFullUpNoPruneRetainsOmittedServices(t *testing.T) {
	for _, engine := range []string{"docker", "podman"} {
		for _, noPrune := range []bool{false, true} {
			t.Run(engine+map[bool]string{false: "/legacy-prune", true: "/no-prune"}[noPrune], func(t *testing.T) {
				e := newDisposableUpEngine().preMutationEngine
				cfg := disposableConfig()
				cfg.Engine = engine
				err := runUpConfig(context.Background(), commandOptions{NoPrune: noPrune, Quiet: true, Timeout: time.Second}, cfg, nil, false, "", func(context.Context, *config.DillConfig) (orchestrator.Engine, error) { return e, nil })
				if err != nil {
					t.Fatal(err)
				}
				events := strings.Join(e.events, ",")
				removed := strings.Contains(events, "remove:orphan-id")
				if removed == noPrune || strings.Contains(events, "remove-volume") {
					t.Fatalf("noPrune=%t mutations=%v", noPrune, e.events)
				}
			})
		}
	}
}

func TestNoPruneStillRejectsForeignDesiredContainer(t *testing.T) {
	for _, engine := range []string{"docker", "podman"} {
		e := newDisposableUpEngine().preMutationEngine
		e.live["test_app"] = &orchestrator.LiveConfig{ID: "foreign"}
		cfg := disposableConfig()
		cfg.Engine = engine
		err := runUpConfig(context.Background(), commandOptions{NoPrune: true, Quiet: true}, cfg, nil, false, "", func(context.Context, *config.DillConfig) (orchestrator.Engine, error) { return e, nil })
		if !errors.Is(err, orchestrator.ErrOwnershipConflict) || len(e.events) != 0 {
			t.Fatalf("%s: %v mutations=%v", engine, err, e.events)
		}
	}
}
