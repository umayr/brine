package plan

import (
	"context"
	"errors"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

type ownershipEngine struct {
	enginetest.Empty
	live         *orchestrator.LiveConfig
	inspectErr   error
	inspected    string
	imageLookups int
	listed       []string
}

func (e *ownershipEngine) InspectConfig(_ context.Context, name string) (*orchestrator.LiveConfig, error) {
	e.inspected = name
	return e.live, e.inspectErr
}

func (e *ownershipEngine) LocalImageID(context.Context, string, string) (string, error) {
	e.imageLookups++
	return "", nil
}

func (e *ownershipEngine) ListStack(context.Context, string) ([]string, error) { return e.listed, nil }

func TestComputeRechecksOrphanOwnership(t *testing.T) {
	for _, tc := range []struct {
		stack string
		owned bool
	}{
		{"app", true}, {"replacement", false},
	} {
		t.Run(tc.stack, func(t *testing.T) {
			e := &ownershipEngine{listed: []string{"old-name"}, live: &orchestrator.LiveConfig{
				SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": tc.stack, "dill.service": "retired"},
			}}
			p, err := Compute(context.Background(), &config.DillConfig{}, e, "app")
			if tc.owned {
				if err != nil || len(p.Changes) != 1 || p.Changes[0].Kind != KindRemove || p.Changes[0].Service != "old-name" {
					t.Fatalf("owned orphan: plan=%+v err=%v", p, err)
				}
			} else if p != nil || !errors.Is(err, orchestrator.ErrOwnershipConflict) {
				t.Fatalf("foreign replacement: plan=%+v err=%v", p, err)
			}
		})
	}
}

func TestComputeChecksOwnership(t *testing.T) {
	for _, customName := range []string{"", "shared-web"} {
		for _, tc := range []struct {
			name   string
			labels map[string]string
		}{
			{"unmanaged", nil},
			{"other stack", map[string]string{"dill.managed": "true", "dill.stack": "other", "dill.service": "web"}},
			{"other service", map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": "db"}},
		} {
			t.Run(customName+"/"+tc.name, func(t *testing.T) {
				engine := &ownershipEngine{live: &orchestrator.LiveConfig{Image: "busybox", SystemLabels: tc.labels}}
				cfg := &config.DillConfig{Services: map[string]*config.Service{"web": {Image: "busybox", ContainerName: customName}}}
				p, err := Compute(context.Background(), cfg, engine, "app")
				if p != nil || !errors.Is(err, orchestrator.ErrOwnershipConflict) {
					t.Fatalf("Compute = %v, %v; want ownership conflict", p, err)
				}
				if engine.imageLookups != 0 {
					t.Fatal("resolved image before rejecting foreign ownership")
				}
				wantName := customName
				if wantName == "" {
					wantName = "app_web"
				}
				if engine.inspected != wantName {
					t.Fatalf("inspected %q, want %q", engine.inspected, wantName)
				}
			})
		}
	}
}

func TestComputeOwnedAndAbsentContainers(t *testing.T) {
	for _, tc := range []struct {
		name string
		live *orchestrator.LiveConfig
		err  error
		want ChangeKind
	}{
		{"absent", nil, orchestrator.ErrNotFound, KindCreate},
		{"matching", &orchestrator.LiveConfig{Image: "busybox", SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": "web"}}, nil, KindNoop},
		{"changed", &orchestrator.LiveConfig{Image: "old-image", SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": "web"}}, nil, KindRecreate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := &ownershipEngine{live: tc.live, inspectErr: tc.err}
			cfg := &config.DillConfig{Services: map[string]*config.Service{"web": {Image: "busybox"}}}
			p, err := Compute(context.Background(), cfg, engine, "app")
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Changes) != 1 || p.Changes[0].Kind != tc.want {
				t.Fatalf("changes = %+v, want %v", p.Changes, tc.want)
			}
		})
	}
}
