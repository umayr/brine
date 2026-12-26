//go:build linux || darwin

package host

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
	"github.com/umayr/brine/dill/internal/plan"
)

// markEngine holds what a restore or a save can leave: a marker or a running
// container.
type markEngine struct {
	enginetest.Empty
	marker    map[string]string
	container *orchestrator.JobState
	stuck     bool
	service   string // the name of the service's container, when it has one
	listErr   error
}

func (e *markEngine) ListStack(context.Context, string) ([]string, error) {
	if e.listErr != nil || e.service == "" {
		return nil, e.listErr
	}
	return []string{e.service}, nil
}
func (e *markEngine) InspectConfig(_ context.Context, name string) (*orchestrator.LiveConfig, error) {
	if name != e.service {
		return nil, orchestrator.ErrNotFound
	}
	return &orchestrator.LiveConfig{ID: "new", SystemLabels: map[string]string{"dill.stack": "app", "dill.service": "db"}}, nil
}

func (e *markEngine) InspectVolume(_ context.Context, name string) (*orchestrator.VolumeInfo, error) {
	if e.marker == nil {
		return nil, nil
	}
	return &orchestrator.VolumeInfo{Name: name, Labels: e.marker}, nil
}
func (e *markEngine) LocalImageID(_ context.Context, image, _ string) (string, error) {
	return image, nil
}
func (e *markEngine) TagImage(context.Context, string, string, string) error { return nil }
func (e *markEngine) RemoveImage(context.Context, string, bool) error        { return nil }
func (e *markEngine) CreateSnapshotMarker(context.Context, string, map[string]string) error {
	return nil
}
func (e *markEngine) RemoveSnapshotMarker(context.Context, string) error {
	e.marker = nil
	return nil
}
func (e *markEngine) InspectJob(context.Context, string) (orchestrator.JobState, error) {
	if e.container == nil {
		return orchestrator.JobState{}, orchestrator.ErrNotFound
	}
	return *e.container, nil
}
func (e *markEngine) StopService(context.Context, string) error {
	if !e.stuck {
		e.container.Running, e.container.Exited = false, true
	}
	return nil
}
func (e *markEngine) RemoveJob(context.Context, string) error {
	e.container = nil
	return nil
}
func (e *markEngine) CreateJob(context.Context, orchestrator.JobSpec) (string, error) { return "", nil }
func (e *markEngine) StartJob(context.Context, string) error                          { return nil }
func (e *markEngine) WaitJob(context.Context, string) (orchestrator.JobResult, error) {
	return orchestrator.JobResult{}, nil
}
func (e *markEngine) ListJobs(_ context.Context, stack string) ([]string, error) {
	if e.container == nil {
		return nil, nil
	}
	return []string{orchestrator.SnapshotContainerName(stack, "db")}, nil
}
func (e *markEngine) ListSnapshotMarkers(_ context.Context, stack string) ([]orchestrator.VolumeInfo, error) {
	if e.marker == nil {
		return nil, nil
	}
	return []orchestrator.VolumeInfo{{Name: orchestrator.SnapshotContainerName(stack, "db"), Labels: e.marker}}, nil
}
func (e *markEngine) ServiceStatus(context.Context, string) (*orchestrator.ContainerStatus, error) {
	return nil, orchestrator.ErrNotFound
}

// leftoverRun is a request that meets the "saving" record of an earlier one.
func leftoverRun(t *testing.T) (*applyRun, context.Context) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	state, err := coordination.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { state.Close() })
	a := &applyRun{h: &Host{state: state}, engine: &markEngine{}, stack: "app", engineID: "DAEMON", out: newEmitter("id", nil),
		byKey: map[string]*item{}, timeout: time.Minute, req: ApplyRequest{RequestID: strings.Repeat("a", 32)},
		ev: &evaluated{cfg: &config.DillConfig{Services: map[string]*config.Service{
			"db": {Image: "app", Snapshot: &config.Snapshot{Image: "tool", Save: []string{"dump"}}}}}}}
	if _, err := (&snapshotRecords{a: a}).Saving("db", "sha256:one"); err != nil {
		t.Fatal(err)
	}
	return a, ctx
}

// runningSnapshot is the container of a save that goes on.
func runningSnapshot() *orchestrator.JobState {
	return &orchestrator.JobState{ID: "c", Running: true, Labels: map[string]string{
		orchestrator.JobStackLabel: "app", orchestrator.JobNameLabel: "snapshot:db"}}
}

// Only an acknowledged request's container is stopped, and the service starts
// only once it is gone.
func TestLeftoverContainer(t *testing.T) {
	t.Parallel()
	a, ctx := leftoverRun(t)
	for name, test := range map[string]struct {
		acknowledged, stuck, starts bool
	}{
		"not acknowledged": {},
		"acknowledged":     {acknowledged: true, starts: true},
		"will not stop":    {acknowledged: true, stuck: true},
	} {
		engine := &markEngine{container: runningSnapshot(), stuck: test.stuck}
		l, err := a.h.one(ctx, engine)
		if err != nil || l == nil {
			t.Fatal(l, err)
		}
		if l.blocks() == false {
			t.Fatal(name, "a running container did not block")
		}
		if test.acknowledged {
			l.acknowledged = true
			err = a.stopLeftover(ctx, engine, l)
		} else {
			err = a.clearLeftovers(ctx, engine, []string{"db"}, clearing{})
		}
		if (err == nil) != test.starts || (engine.container == nil) != test.starts {
			t.Error(name, err, engine.container)
		}
	}
}

// one is what was left for the service "db".
func (h *Host) one(ctx context.Context, engine orchestrator.Engine) (*leftover, error) {
	left, err := h.leftovers(ctx, engine, "DAEMON", "app", []string{"db"})
	return left["db"], err
}

// A block that was removed does not free the service of what its save left.
func TestLeftoverWithoutBlock(t *testing.T) {
	t.Parallel()
	a, ctx := leftoverRun(t)
	a.ev.cfg.Services["db"].Snapshot = nil
	computed := &plan.Plan{Changes: []plan.Change{{Service: "db", Kind: plan.KindNoop}}}
	var found observed
	if err := a.h.observeSnapshots(ctx, &markEngine{container: runningSnapshot()}, "DAEMON", &evaluated{cfg: a.ev.cfg, stack: "app"}, computed, &found); err != nil {
		t.Fatal(err)
	}
	if checks := snapshotChecks(a.ev.cfg, Request{}, nil, computed, found); len(checks) != 1 || checks[0].Status != CheckFail {
		t.Error(checks)
	}
	found.left["db"].acknowledged = true
	if checks := snapshotChecks(a.ev.cfg, Request{}, nil, computed, found); len(checks) != 1 || checks[0].Status != CheckUnknown {
		t.Error("acknowledged:", checks)
	}
}
