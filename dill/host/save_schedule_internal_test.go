//go:build linux || darwin

package host

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/plan"
)

// A schedule decides nothing about whether a save is needed, or whether a
// stored copy can be removed.
func TestASaveScheduleChangesNoStepOrPlace(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "identity.key"), bytes.Repeat([]byte("k"), 32), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	state, err := coordination.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { state.Close() })
	h := &Host{state: state}
	snapshot := &config.Snapshot{Image: "tool", Save: []string{"dump"}, Remove: []string{"forget"},
		Environment: map[string]string{"A": "x"}, Mounts: []json.RawMessage{json.RawMessage(`{"type":"bind","source":"/srv","target":"/copies"}`)}}
	cfg := &config.DillConfig{Services: map[string]*config.Service{"db": {Image: "db:2", Snapshot: snapshot}}}
	computed := &plan.Plan{Changes: []plan.Change{{Service: "db", Kind: plan.KindCreate}}}
	every := config.GracePeriod(3600)
	var place string
	var steps []SnapshotStep
	for i, schedule := range []*config.Schedule{nil, {At: "03:00"}, {Every: &every}} {
		snapshot.Schedule = schedule
		at := h.place(cfg, "app", "db")
		got := snapshotSteps(cfg, Request{}, computed, observed{lastImages: map[string]string{"db": "sha256:1"}})
		if i == 0 {
			place, steps = at, got
			continue
		}
		if at == "" || at != place {
			t.Errorf("%+v: the place %q, without a schedule %q", schedule, at, place)
		}
		if len(got) != 1 || !reflect.DeepEqual(got, steps) {
			t.Errorf("%+v: %+v, without a schedule %+v", schedule, got, steps)
		}
	}
}
