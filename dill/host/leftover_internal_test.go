//go:build linux || darwin

package host

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
)

// markEngine holds what a save can leave: a marker or a running container.
type markEngine struct {
	orchestrator.Engine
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

// scripted gives one state until it is cancelled and another after.
type scripted struct {
	SnapshotRunner
	before, after HostRunState // "" is an error
	cancelErr     error
	cancelled     bool
}

func (s *scripted) Lookup(context.Context, string) (HostRunState, error) {
	state := s.before
	if s.cancelled {
		state = s.after
	}
	if state == "" {
		return "", errors.New("no record")
	}
	return state, nil
}
func (s *scripted) Cancel(context.Context, string) error {
	s.cancelled = true
	return s.cancelErr
}

// leftoverRun is a request that meets the "saving" record of an earlier one.
func leftoverRun(t *testing.T, runner SnapshotRunner) (*applyRun, context.Context) {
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
	a := &applyRun{h: &Host{state: state, snapshots: runner}, stack: "app", engineID: "DAEMON", out: newEmitter("id", nil),
		byKey: map[string]*item{}, timeout: time.Minute, req: ApplyRequest{RequestID: strings.Repeat("a", 32)},
		ev: &evaluated{cfg: &config.DillConfig{Services: map[string]*config.Service{
			"db": {Image: "app", Snapshot: &config.Snapshot{Host: "zfs"}}}}}}
	if _, err := (&snapshotRecords{a: a}).Saving("db", "sha256:one"); err != nil {
		t.Fatal(err)
	}
	return a, ctx
}

// marked is what a killed save of the recorded run left.
func marked(t *testing.T, a *applyRun) *markEngine {
	file, err := a.h.readSnapshots("DAEMON", "app")
	if err != nil || len(file.Records) != 1 {
		t.Fatal(file.Records, err)
	}
	return &markEngine{marker: map[string]string{orchestrator.JobStackLabel: "app", orchestrator.JobNameLabel: "snapshot:db",
		orchestrator.SnapshotRunLabel: file.Records[0].ID, orchestrator.SnapshotRequestLabel: strings.Repeat("b", 32),
		orchestrator.SnapshotHostLabel: "zfs"}}
}

// Without the operator's word only a run proven stopped is got past, and with
// it only one still running is not.
func TestLeftoverHostCommand(t *testing.T) {
	failed := errors.New("no")
	for name, test := range map[string]struct {
		runner       scripted
		acknowledged bool
		starts       bool
		record       SnapshotState
		byWord       bool
	}{
		"ended, succeeded":              {runner: scripted{before: HostSucceeded}, starts: true, record: SnapshotSaved},
		"ended, failed":                 {runner: scripted{before: HostFailed}, starts: true, record: SnapshotFailed},
		"ended, stopped":                {runner: scripted{before: HostStopped}, starts: true, record: SnapshotFailed},
		"never started":                 {runner: scripted{before: HostNotStarted}, starts: true, record: SnapshotFailed},
		"running":                       {runner: scripted{before: HostRunning}, record: SnapshotSaving},
		"unknown":                       {runner: scripted{before: HostUnknown}, record: SnapshotSaving},
		"killed before Run":             {runner: scripted{}, record: SnapshotSaving},
		"acked, before Run":             {runner: scripted{after: HostNotStarted}, acknowledged: true, starts: true, record: SnapshotFailed},
		"acked, stops when told":        {runner: scripted{before: HostRunning, after: HostStopped}, acknowledged: true, starts: true, record: SnapshotFailed},
		"acked, unknown":                {runner: scripted{after: HostUnknown}, acknowledged: true, starts: true, record: SnapshotUnknown, byWord: true},
		"acked, lookup errs":            {runner: scripted{}, acknowledged: true, starts: true, record: SnapshotUnknown, byWord: true},
		"acked, cancel errs":            {runner: scripted{after: HostNotStarted, cancelErr: failed}, acknowledged: true, starts: true, record: SnapshotUnknown, byWord: true},
		"acked, cancel errs, seen done": {runner: scripted{after: HostSucceeded, cancelErr: failed}, acknowledged: true, starts: true, record: SnapshotSaved},
	} {
		t.Run(name, func(t *testing.T) {
			a, ctx := leftoverRun(t, &test.runner)
			engine := marked(t, a)
			l, err := a.h.one(ctx, engine)
			if err != nil || l == nil || l.command != "zfs" || l.runID == "" || l.acknowledged {
				t.Fatal(l, err)
			}
			l.acknowledged = test.acknowledged
			err = a.clearLeftover(ctx, engine, l)
			if (err == nil) != test.starts || (engine.marker == nil) != test.starts {
				t.Fatal(err, engine.marker)
			}
			if err != nil && !errors.Is(err, orchestrator.ErrSnapshotRunning) {
				t.Error(err)
			}
			// A run that was never cancelled is not, without the operator.
			if test.runner.cancelled && !test.acknowledged {
				t.Error("cancelled without an acknowledgement")
			}
			file, err := a.h.readSnapshots("DAEMON", "app")
			if err != nil || len(file.Records) != 1 {
				t.Fatal(file.Records, err)
			}
			if file.Records[0].State != test.record {
				t.Error("record:", file.Records[0].State)
			}
			if (a.notes["db"] != "") != test.byWord {
				t.Error("note:", a.notes)
			}
		})
	}
}

// A marker someone removed is made up for by the record.
func TestLeftoverRecordWithoutMarker(t *testing.T) {
	a, ctx := leftoverRun(t, &scripted{before: HostRunning, after: HostUnknown})
	l, err := a.h.one(ctx, &markEngine{})
	if err != nil || !l.blocks() || l.marker || l.command != "zfs" {
		t.Fatal(l, err)
	}
	if err := a.clearLeftovers(ctx, &markEngine{}, []string{"db"}, clearing{}); err == nil {
		t.Fatal("started beside a running command")
	}
	// A service that saves has it stopped, and only goes on once it has.
	saving := map[string]bool{"db": true}
	if err := a.clearLeftovers(ctx, &markEngine{}, []string{"db"}, clearing{saving: saving}); err == nil {
		t.Fatal("saved beside a running command")
	}
	a.h.snapshots = &scripted{after: HostStopped}
	if err := a.clearLeftovers(ctx, &markEngine{}, []string{"db"}, clearing{saving: saving}); err != nil {
		t.Fatal(err)
	}
	if file, err := a.h.readSnapshots("DAEMON", "app"); err != nil || file.Records[0].State != SnapshotFailed {
		t.Fatal(file, err)
	}
}

func TestLeftoverContainer(t *testing.T) {
	a, ctx := leftoverRun(t, nil)
	running := func() *orchestrator.JobState {
		return &orchestrator.JobState{ID: "c", Running: true, Labels: map[string]string{
			orchestrator.JobStackLabel: "app", orchestrator.JobNameLabel: "snapshot:db"}}
	}
	for name, test := range map[string]struct {
		acknowledged, stuck, starts bool
	}{
		"not acknowledged": {},
		"acknowledged":     {acknowledged: true, starts: true},
		"will not stop":    {acknowledged: true, stuck: true},
	} {
		engine := &markEngine{container: running(), stuck: test.stuck}
		l, err := a.h.one(ctx, engine)
		if err != nil || l == nil {
			t.Fatal(l, err)
		}
		l.acknowledged = test.acknowledged
		err = a.clearLeftover(ctx, engine, l)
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

// named answers about a command's name.
type named struct {
	SnapshotRunner
	allowed bool
	err     error
}

func (n named) Allowed(context.Context, string, string, SnapshotOperation) (bool, error) {
	return n.allowed, n.err
}

// A name the runner does not allow, or cannot be asked about, fails the check,
// and the runner's own words are not copied.
func TestSnapshotAllowed(t *testing.T) {
	for name, test := range map[string]struct {
		runner SnapshotRunner
		want   string // "" for no check
	}{
		"allowed":     {named{allowed: true}, ""},
		"not allowed": {named{}, "is not allowed for this stack"},
		"an error":    {named{err: errors.New("secret words")}, "could not check"},
		"no runner":   {nil, "runs no host commands"},
	} {
		a, ctx := leftoverRun(t, test.runner)
		ev := &evaluated{cfg: a.ev.cfg, stack: "other"}
		computed := &plan.Plan{Changes: []plan.Change{{Service: "db", Kind: plan.KindRecreate}}}
		var found observed
		if err := a.h.observeSnapshots(ctx, &markEngine{}, "DAEMON", ev, computed, &found); err != nil {
			t.Fatal(name, err)
		}
		steps := []SnapshotStep{{Service: "db", Action: SnapshotSave, Host: "zfs"}}
		checks := snapshotChecks(ev.cfg, Request{}, steps, computed, found)
		switch {
		case test.want == "" && checks == nil:
		case test.want != "" && len(checks) == 1 && checks[0].Status == CheckFail && strings.Contains(checks[0].Detail, test.want) &&
			!strings.Contains(checks[0].Detail, "secret"):
		default:
			t.Error(name, checks)
		}
		// A restore says it once, and never to skip the safety save.
		steps = []SnapshotStep{{Service: "db", Action: SnapshotSave, Kind: SnapshotSafety, Host: "zfs"},
			{Service: "db", Action: SnapshotRestore, SnapshotID: "snap", Host: "zfs"}}
		checks = snapshotChecks(ev.cfg, Request{Restore: map[string]string{"db": "snap"}}, steps, computed, found)
		if test.want == "" && len(checks) != 0 || test.want != "" &&
			(len(checks) != 1 || !strings.Contains(checks[0].Detail, test.want) || strings.Contains(checks[0].Remedy, "skip")) {
			t.Error(name, "restore:", checks)
		}
	}
}

// A block that was removed does not free the service of what its save left.
func TestLeftoverWithoutBlock(t *testing.T) {
	a, ctx := leftoverRun(t, &scripted{before: HostRunning})
	a.ev.cfg.Services["db"].Snapshot = nil
	computed := &plan.Plan{Changes: []plan.Change{{Service: "db", Kind: plan.KindNoop}}}
	for what, engine := range map[string]*markEngine{
		"a marker": marked(t, a),
		"a container": {container: &orchestrator.JobState{ID: "c", Running: true, Labels: map[string]string{
			orchestrator.JobStackLabel: "app", orchestrator.JobNameLabel: "snapshot:db"}}},
	} {
		var found observed
		if err := a.h.observeSnapshots(ctx, engine, "DAEMON", &evaluated{cfg: a.ev.cfg, stack: "app"}, computed, &found); err != nil {
			t.Fatal(what, err)
		}
		if checks := snapshotChecks(a.ev.cfg, Request{}, nil, computed, found); len(checks) != 1 || checks[0].Status != CheckFail {
			t.Error(what, checks)
		}
		found.left["db"].acknowledged = true
		if checks := snapshotChecks(a.ev.cfg, Request{}, nil, computed, found); len(checks) != 1 || checks[0].Status != CheckUnknown {
			t.Error(what, "acknowledged:", checks)
		}
	}
}
