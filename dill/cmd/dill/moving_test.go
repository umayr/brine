package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// markedEngine has the mark a move of the stack leaves.
type markedEngine struct {
	*failingLifecycleEngine
	orchestrator.SnapshotMarkerEngine // nil: no marker is made or removed
}

func (e markedEngine) InspectVolume(_ context.Context, name string) (*orchestrator.VolumeInfo, error) {
	if name != orchestrator.MoveMarkName("app") {
		return nil, nil
	}
	return &orchestrator.VolumeInfo{Name: name, Labels: map[string]string{orchestrator.MoveMarkLabel: "app", orchestrator.MoveRoleLabel: "source", orchestrator.MoveHostLabel: "nas"}}, nil
}

func (markedEngine) ListSnapshotMarkers(context.Context, string) ([]orchestrator.VolumeInfo, error) {
	return nil, nil
}

// A stack that moves is not started from the terminal, nor its data deleted.
// It can be stopped.
func TestMovingStackIsLeftAlone(t *testing.T) {
	for _, args := range [][]string{{"up", "--yes"}, {"start"}, {"restart"}, {"teardown", "--delete-volumes", "--yes"}, {"down"}} {
		t.Run(args[0], func(t *testing.T) {
			f := &failingLifecycleEngine{fakeEngine: newFakeEngine()}
			f.statuses["app_web"] = &orchestrator.ContainerStatus{Name: "app_web", State: "exited"}
			cfg := testConfig()
			if args[0] == "teardown" {
				cfg.Volumes = map[string]config.VolumeDeclaration{"vol": {Ownership: config.VolumeManaged, Name: "vol"}}
			}
			withTestRuntime(t, markedEngine{f, nil}, cfg, func() {
				_, _, err := captureCommand(t, "", func() error { return run(args) })
				if args[0] == "down" {
					if err != nil {
						t.Fatal(err)
					}
					return
				}
				if !errors.Is(err, orchestrator.ErrStackMoving) || !strings.Contains(err.Error(), "nas") {
					t.Errorf("not refused: %v", err)
				}
				if i := slices.IndexFunc(f.calls, func(c string) bool {
					return strings.HasPrefix(c, "start") || strings.HasPrefix(c, "create") || strings.HasPrefix(c, "volume") || strings.HasPrefix(c, "remove")
				}); i >= 0 {
					t.Errorf("changed the engine: %v", f.calls)
				}
			})
		})
	}
}
