package engine

import (
	"context"
	"errors"
	"testing"
)

type guardEngine struct {
	Engine
	info               *ContainerInfo
	inspectErr         error
	started, restarted string
}

func (e *guardEngine) InspectContainer(context.Context, string) (*ContainerInfo, error) {
	return e.info, e.inspectErr
}
func (e *guardEngine) StartContainer(_ context.Context, id string) error { e.started = id; return nil }
func (e *guardEngine) RestartContainer(_ context.Context, id string) error {
	e.restarted = id
	return nil
}

func TestLifecycleGuard(t *testing.T) {
	ctx := context.Background()
	managed := func() *ContainerInfo {
		return &ContainerInfo{ID: "immutable-id", Stack: "demo", Labels: map[string]string{"dill.managed": "true", "dill.stack": "demo", "dill.service": "web"}}
	}
	for _, tc := range []struct {
		name       string
		info       *ContainerInfo
		inspectErr error
		allow      bool
	}{
		{"ordinary", &ContainerInfo{ID: "ordinary"}, nil, true}, {"managed", managed(), nil, false}, {"ambiguous", &ContainerInfo{ID: "id", Stack: "demo", Labels: map[string]string{"dill.stack": "demo"}}, nil, false}, {"missing-id", &ContainerInfo{}, nil, false}, {"inspect", nil, errors.New("synthetic"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &guardEngine{info: tc.info, inspectErr: tc.inspectErr}
			g := &LifecycleGuard{Engine: e}
			err := g.StartContainer(ctx, "mutable-name")
			if (err == nil) != tc.allow {
				t.Fatalf("start %v", err)
			}
			if tc.name == "managed" && !errors.Is(err, ErrCheckedUpRequired) {
				t.Fatalf("managed start denial: %v", err)
			}
			err = g.RestartContainer(ctx, "mutable-name")
			allowRestart := tc.name == "ordinary"
			if (err == nil) != allowRestart || (!allowRestart && e.restarted != "") {
				t.Fatalf("restart %v, called with %q", err, e.restarted)
			}
			if tc.name == "managed" && !errors.Is(err, ErrCheckedUpRequired) {
				t.Fatalf("managed restart denial: %v", err)
			}
			if allowRestart && e.restarted != tc.info.ID {
				t.Fatal("restart did not use immutable ID")
			}
			if tc.allow && e.started != tc.info.ID {
				t.Fatal("not immutable ID")
			}
			if !tc.allow && (e.started != "" || e.restarted != "") {
				t.Fatal("mutated denied container")
			}
		})
	}
	for _, value := range []string{"true", "false", ""} {
		e := &guardEngine{info: managed()}
		e.info.Labels["dill.secret-enabled"] = value
		g := &LifecycleGuard{Engine: e}
		if g.RestartContainer(ctx, "x") == nil {
			t.Fatal("marker permitted")
		}
	}
}

// The wrapper itself refuses, for whoever calls it, and marks the row.
func TestLifecycleGuardOwnContainer(t *testing.T) {
	ctx := context.Background()
	for name, e := range map[string]*guardEngine{
		"own":     {info: &ContainerInfo{ID: "own"}},
		"inspect": {inspectErr: errors.New("synthetic")},
		"no ID":   {info: &ContainerInfo{}},
	} {
		g := &LifecycleGuard{Engine: e, Self: "own"}
		// guardEngine has no StopContainer: reaching it panics.
		if g.StopContainer(ctx, "x") == nil || g.RestartContainer(ctx, "x") == nil || RefuseOwn(ctx, g, "x") == nil || e.restarted != "" {
			t.Fatalf("%s: not refused, restarted %q", name, e.restarted)
		}
	}
	g := &LifecycleGuard{Engine: &guardEngine{info: &ContainerInfo{ID: "own"}}, Self: "own"}
	if c, err := g.InspectContainer(ctx, "x"); err != nil || !c.Self {
		t.Fatalf("not marked: %+v %v", c, err)
	}
}
