package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// mountDataVolume declares a plain managed volume "data" and mounts it at /data
// in the named services.
func mountDataVolume(cfg *config.DillConfig, services ...string) {
	volumes := map[string]config.VolumeDeclaration{"data": {Ownership: config.VolumeManaged}}
	cfg.Volumes = volumes
	for _, svc := range cfg.Services {
		svc.DeclaredVolumes = volumes
	}
	for _, name := range services {
		cfg.Services[name].Mounts = []json.RawMessage{json.RawMessage(`{"type":"volume","volume":"data","target":"/data"}`)}
	}
}

func noPruneConfig(engine string) *config.DillConfig {
	cfg := &config.DillConfig{Name: "test", Engine: engine, Services: map[string]*config.Service{"app": {Image: "synthetic", PullPolicy: "never"}}}
	mountDataVolume(cfg, "app")
	return cfg
}

func orphanedEngine() *preMutationEngine {
	return &preMutationEngine{recordingUpEngine: &recordingUpEngine{fakeEngine: newFakeEngine()}, live: map[string]*orchestrator.LiveConfig{"test_orphan": ownedPreMutationOrphan()}}
}

func TestFullUpNoPruneRetainsOmittedServices(t *testing.T) {
	t.Parallel()
	for _, engine := range []string{"docker", "podman"} {
		for _, noPrune := range []bool{false, true} {
			t.Run(engine+map[bool]string{false: "/prune", true: "/no-prune"}[noPrune], func(t *testing.T) {
				e := orphanedEngine()
				err := runUpConfig(context.Background(), commandOptions{NoPrune: noPrune, Quiet: true, Timeout: time.Second}, noPruneConfig(engine), nil, false, "", func(context.Context, *config.DillConfig) (orchestrator.Engine, error) { return e, nil })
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
	t.Parallel()
	for _, engine := range []string{"docker", "podman"} {
		e := orphanedEngine()
		e.live["test_app"] = &orchestrator.LiveConfig{ID: "foreign"}
		err := runUpConfig(context.Background(), commandOptions{NoPrune: true, Quiet: true}, noPruneConfig(engine), nil, false, "", func(context.Context, *config.DillConfig) (orchestrator.Engine, error) { return e, nil })
		if !errors.Is(err, orchestrator.ErrOwnershipConflict) || len(e.events) != 0 {
			t.Fatalf("%s: %v mutations=%v", engine, err, e.events)
		}
	}
}
