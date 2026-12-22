package plan

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

type volumeEngine struct{ networkEngine }

func (*volumeEngine) PlanVolume(context.Context, string, string, config.VolumeDeclaration) (string, error) {
	return "create managed", nil
}

// A volume only a job mounts is listed when the plan runs the job from a hook.
func TestPlanListsVolumesOfHookedJobs(t *testing.T) {
	declared := map[string]config.VolumeDeclaration{"state": {Ownership: config.VolumeManaged, Driver: "local"}}
	job := &config.Job{Image: "img", Command: []string{"true"}, DeclaredVolumes: declared,
		Mounts: []json.RawMessage{json.RawMessage(`{"type":"volume","volume":"state","target":"/state"}`)}}
	for name, tc := range map[string]struct {
		hooked bool
		want   []VolumeAction
	}{
		"hooked": {true, []VolumeAction{{"app_state", "create managed"}}},
		"not":    {false, nil},
	} {
		svc := &config.Service{Image: "img", DeclaredVolumes: declared}
		if tc.hooked {
			svc.Hooks = &config.LifecycleHooks{BeforeUp: []config.Hook{{Job: "migrate", OnChange: "createOrReplace"}}}
		}
		cfg := &config.DillConfig{Engine: "docker", Volumes: declared, Jobs: map[string]*config.Job{"migrate": job},
			Services: map[string]*config.Service{"web": svc}}
		p, err := Compute(context.Background(), cfg, &volumeEngine{}, "app")
		if err != nil {
			t.Fatal(name, err)
		}
		p.PopulateHooks(cfg)
		p.PopulateHooks(cfg)
		if !slices.Equal(p.Volumes, tc.want) {
			t.Fatal(name, p.Volumes)
		}
	}
}
