package core

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

// saveEngine is a service "db" and the containers its saves run in.
type saveEngine struct {
	enginetest.Empty
	log     []string
	running bool // the service
	helper  *orchestrator.JobState
	spec    orchestrator.JobSpec

	result  orchestrator.JobResult
	waitErr error
	block   bool   // WaitJob waits for its context
	stuck   bool   // the helper does not stop
	named   string // the container under the service's name

	listed   int
	marker   map[string]string // the labels of the service's marker
	unmarked bool              // a marker cannot be created
	stays    bool              // the service's container cannot be removed
}

func (e *saveEngine) InspectVolume(_ context.Context, name string) (*orchestrator.VolumeInfo, error) {
	if e.marker == nil {
		return nil, nil
	}
	return &orchestrator.VolumeInfo{Name: name, Labels: e.marker}, nil
}
func (e *saveEngine) CreateSnapshotMarker(_ context.Context, _ string, labels map[string]string) error {
	if e.unmarked {
		return errors.New("no volumes")
	}
	e.log, e.marker = append(e.log, "mark"), labels
	return nil
}
func (e *saveEngine) RemoveSnapshotMarker(context.Context, string) error {
	e.log, e.marker = append(e.log, "unmark"), nil
	return nil
}

func (e *saveEngine) StopService(_ context.Context, id string) error {
	e.log = append(e.log, "stop "+id)
	if id == "old" {
		e.running = false
	} else if e.helper != nil && !e.stuck {
		e.helper.Running, e.helper.Exited = false, true
	}
	return nil
}
func (e *saveEngine) StartExisting(_ context.Context, id string) error {
	e.log = append(e.log, "start "+id)
	e.running = true
	return nil
}
func (e *saveEngine) InspectConfig(context.Context, string) (*orchestrator.LiveConfig, error) {
	if e.named == "" {
		return nil, orchestrator.ErrNotFound
	}
	return &orchestrator.LiveConfig{ID: e.named, ImageID: "one", SystemLabels: map[string]string{
		"dill.managed": "true", "dill.stack": "app", "dill.service": "db"}}, nil
}
func (e *saveEngine) ServiceStatus(context.Context, string) (*orchestrator.ContainerStatus, error) {
	state := "exited"
	if e.running {
		state = "running"
	}
	return &orchestrator.ContainerStatus{State: state}, nil
}
func (e *saveEngine) CreateJob(_ context.Context, spec orchestrator.JobSpec) (string, error) {
	e.log, e.spec = append(e.log, "create"), spec
	e.helper = &orchestrator.JobState{ID: "helper", Labels: spec.Labels, Created: true}
	return "helper", nil
}
func (e *saveEngine) StartJob(context.Context, string) error {
	e.log = append(e.log, "run")
	e.helper.Created, e.helper.Running = false, true
	return nil
}
func (e *saveEngine) WaitJob(ctx context.Context, _ string) (orchestrator.JobResult, error) {
	if e.block {
		<-ctx.Done()
		return orchestrator.JobResult{}, ctx.Err()
	}
	if e.waitErr == nil {
		e.helper.Running, e.helper.Exited = false, true
	}
	return e.result, e.waitErr
}
func (e *saveEngine) RemoveJob(context.Context, string) error {
	e.log, e.helper = append(e.log, "remove"), nil
	return nil
}
func (e *saveEngine) InspectJob(context.Context, string) (orchestrator.JobState, error) {
	if e.helper == nil {
		return orchestrator.JobState{}, orchestrator.ErrNotFound
	}
	return *e.helper, nil
}
func (e *saveEngine) ListJobs(_ context.Context, stack string) ([]string, error) {
	e.listed++
	if e.helper == nil {
		return nil, nil
	}
	return []string{orchestrator.SnapshotContainerName(stack, "db")}, nil
}
func (e *saveEngine) ListSnapshotMarkers(_ context.Context, stack string) ([]orchestrator.VolumeInfo, error) {
	e.listed++
	if e.marker == nil {
		return nil, nil
	}
	return []orchestrator.VolumeInfo{{Name: orchestrator.SnapshotContainerName(stack, "db"), Labels: e.marker}}, nil
}

type saveRecords struct {
	log          *[]string
	states       []SnapshotState
	running      []bool   // of each end: something of it may still run
	restarted    []string // services reported back
	failSaving   bool
	failRecorded bool
}

func (r *saveRecords) LastImage(string) (string, error) { return "", nil }
func (r *saveRecords) NotNeeded(string)                 {}
func (r *saveRecords) Saving(string, string) (string, error) {
	if r.failSaving {
		return "", errors.New("disk full")
	}
	*r.log = append(*r.log, "record saving")
	return "id1", nil
}
func (r *saveRecords) Restarted(service string, back bool, _ []string) {
	if back {
		r.restarted = append(r.restarted, service)
	}
}
func (r *saveRecords) Saved(_, _ string, state SnapshotState, _ string, stopped bool) error {
	r.states, r.running = append(r.states, state), append(r.running, !stopped)
	if r.failRecorded {
		return errors.New("disk full")
	}
	return nil
}

func saveSetup(spec config.Snapshot) (*snapshotRun, *saveEngine, *saveRecords) {
	engine := &saveEngine{running: true, named: "old", result: orchestrator.JobResult{Known: true}}
	records := &saveRecords{log: &engine.log}
	run := &snapshotRun{engine: engine, stack: "app", recorder: records, needs: map[string]*snapshotNeed{
		"db": {service: "db", spec: &spec, container: "app_db", containerID: "old", running: true, current: "one"}}}
	return run, engine, records
}

func TestSnapshotSave(t *testing.T) {
	spec := config.Snapshot{Image: "tool", Save: []string{"dump"}, Environment: map[string]string{"A": "b"}}
	one := config.GracePeriod(1)
	timed := spec
	timed.Timeout = &one
	running := spec
	running.SaveWhile = "running"
	for name, test := range map[string]struct {
		spec    config.Snapshot
		arrange func(*saveEngine, *saveRecords)
		state   SnapshotState // "" for no error and a saved record
		writing bool
		log     []string
		// restarted says whether the service is started again afterwards,
		// as it is while its old container is there.
		restarted bool
	}{
		"saved, stopped for it": {spec: spec,
			log: []string{"record saving", "stop old", "create", "run", "remove"}, restarted: true},
		"saved while running": {spec: running, log: []string{"record saving", "create", "run", "remove"}},
		"the command fails": {spec: spec, arrange: func(e *saveEngine, _ *saveRecords) { e.result.ExitCode = 3 },
			state: SnapshotFailed, log: []string{"record saving", "stop old", "create", "run", "remove"}, restarted: true},
		"it times out": {spec: timed, arrange: func(e *saveEngine, _ *saveRecords) { e.block = true },
			state: SnapshotFailed, log: []string{"record saving", "stop old", "create", "run", "stop helper", "remove"}, restarted: true},
		"the engine loses it": {spec: spec, arrange: func(e *saveEngine, _ *saveRecords) { e.waitErr = errors.New("gone") },
			state: SnapshotUnknown, log: []string{"record saving", "stop old", "create", "run", "stop helper", "remove"}, restarted: true},
		"it will not stop": {spec: spec, arrange: func(e *saveEngine, _ *saveRecords) { e.waitErr, e.stuck = errors.New("gone"), true },
			state: SnapshotUnknown, writing: true, log: []string{"record saving", "stop old", "create", "run", "stop helper"}},
		"the start of the record fails": {spec: spec, arrange: func(_ *saveEngine, r *saveRecords) { r.failSaving = true },
			state: SnapshotFailed},
		"the end of the record fails": {spec: spec, arrange: func(_ *saveEngine, r *saveRecords) { r.failRecorded = true },
			state: SnapshotFailed, log: []string{"record saving", "stop old", "create", "run", "remove"}, restarted: true},
		"one left running": {spec: spec, arrange: func(e *saveEngine, _ *saveRecords) {
			e.helper = &orchestrator.JobState{ID: "left", Running: true, Labels: map[string]string{
				orchestrator.JobStackLabel: "app", orchestrator.JobNameLabel: "snapshot:db"}}
		}, log: []string{"stop left", "remove", "record saving", "stop old", "create", "run", "remove"}, restarted: true},
	} {
		t.Run(name, func(t *testing.T) {
			run, engine, records := saveSetup(test.spec)
			if test.arrange != nil {
				test.arrange(engine, records)
			}
			err := run.save(context.Background(), "db")
			var failure *SnapshotError
			switch {
			case test.state == "" && err != nil:
				t.Fatal(err)
			case test.state != "" && (!errors.As(err, &failure) || failure.State != test.state || failure.Writing != test.writing):
				t.Fatal(err)
			}
			if errors.Is(err, orchestrator.ErrStillWriting) != test.writing {
				t.Error("still writing:", err)
			}
			if !slices.Equal(engine.log, test.log) {
				t.Errorf("did %q, want %q", engine.log, test.log)
			}
			if test.state == "" && !slices.Equal(records.states, []SnapshotState{SnapshotSaved}) {
				t.Error(records.states)
			}
			engine.log = nil
			if err := run.restart(context.Background()); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(engine.log, "start old") != test.restarted {
				t.Error("after it:", engine.log)
			}
			if (len(records.restarted) == 1) != test.restarted {
				t.Error("reported:", records.restarted)
			}
			if len(records.running) > 0 && records.running[len(records.running)-1] != test.writing {
				t.Error("stopped:", records.running)
			}
		})
	}
}

// A cancel is an unknown end, and the command is told its ID.
func TestSnapshotSaveCancelled(t *testing.T) {
	run, engine, records := saveSetup(config.Snapshot{Image: "tool", Save: []string{"dump"}})
	engine.block = true
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel) // while the command runs
	err := run.save(ctx, "db")
	var failure *SnapshotError
	if !errors.As(err, &failure) || failure.State != SnapshotUnknown || failure.Writing ||
		!slices.Equal(records.states, []SnapshotState{SnapshotUnknown}) {
		t.Fatal(err, records.states)
	}
	env := strings.Join(engine.spec.Env, " ")
	for _, want := range []string{"DILL_SNAPSHOT_ID=id1", "DILL_SNAPSHOT_OPERATION=save", "DILL_SNAPSHOT_SERVICE=db", "DILL_SNAPSHOT_STACK=app"} {
		if !strings.Contains(env, want) {
			t.Error(want, "missing from", env)
		}
	}
	if engine.spec.Network != "app" {
		t.Error(engine.spec.Network)
	}
}

// A container that was set aside is not started beside what took its name, nor
// when nothing holds the name.
func TestSnapshotRestartOnlyTheServicesContainer(t *testing.T) {
	for name, named := range map[string]string{
		"updated, but the previous container was not removed": "new",
		"not rolled back, the replacement still there":        "new",
		"not rolled back, the previous one still set aside":   "",
	} {
		run, engine, _ := saveSetup(config.Snapshot{Image: "tool", Save: []string{"dump"}})
		if err := run.save(context.Background(), "db"); err != nil {
			t.Fatal(err)
		}
		engine.named, engine.log = named, nil
		if err := run.restart(context.Background()); err != nil {
			t.Fatal(name, err)
		}
		if slices.Contains(engine.log, "start old") {
			t.Error(name, engine.log)
		}
	}
}

func TestCheckSnapshotIdle(t *testing.T) {
	engine := &saveEngine{}
	ctx := context.Background()
	if err := orchestrator.CheckSnapshotIdle(ctx, engine, "app", "db"); err != nil {
		t.Fatal(err)
	}
	engine.helper = &orchestrator.JobState{ID: "left", Running: true, Labels: map[string]string{
		orchestrator.JobStackLabel: "app", orchestrator.JobNameLabel: "snapshot:db"}}
	err := orchestrator.CheckSnapshotIdle(ctx, engine, "app", "db")
	if !errors.Is(err, orchestrator.ErrSnapshotRunning) || !strings.Contains(err.Error(), orchestrator.SnapshotContainerName("app", "db")) {
		t.Fatal(err)
	}
	engine.helper.Running = false
	if err := orchestrator.CheckSnapshotIdle(ctx, engine, "app", "db"); err != nil {
		t.Fatal(err)
	}
}

// A stack with nothing left behind costs one list of its containers and one of
// its markers, however many services it has.
func TestCheckSnapshotIdleCost(t *testing.T) {
	engine := &saveEngine{}
	if err := orchestrator.CheckSnapshotIdle(context.Background(), engine, "app", "a", "b", "c", "db"); err != nil {
		t.Fatal(err)
	}
	if engine.listed != 2 {
		t.Error(engine.listed, "lists")
	}
}
