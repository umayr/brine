package core

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func (e *saveEngine) RemoveService(_ context.Context, id string) error {
	e.log = append(e.log, "remove "+id)
	if e.stays {
		return errors.New("in use")
	}
	e.named = ""
	return nil
}

type restoreRecords struct {
	log     *[]string
	unknown bool

	failRestoring, failRestored, failCreated bool
}

func (r *restoreRecords) say(what string) { *r.log = append(*r.log, what) }
func (r *restoreRecords) Unknown(string) (bool, error) {
	return r.unknown, nil
}
func (r *restoreRecords) Restoring(_, _, _ string) (string, error) {
	if r.failRestoring {
		return "", errors.New("disk full")
	}
	r.say("note")
	return "run1", nil
}
func (r *restoreRecords) Marked(string) error { return nil }
func (r *restoreRecords) Restored(string) error {
	if r.failRestored {
		return errors.New("disk full")
	}
	r.say("note restored")
	return nil
}
func (r *restoreRecords) Created(string) error {
	if r.failCreated {
		return errors.New("disk full")
	}
	r.say("note done")
	return nil
}
func (r *restoreRecords) Abandoned(_, _ string, known bool) error {
	if known {
		r.say("note abandoned")
	} else {
		r.say("note still unknown")
	}
	return nil
}
func (r *restoreRecords) Failed(_ string, state SnapshotState, _ string, stopped bool) {
	what := "note " + string(state)
	if !stopped {
		what += " running"
	}
	r.say(what)
}

func restoreSetup(t *testing.T, spec config.Snapshot, runner *fakeRunner) (*snapshotRun, *saveEngine, *restoreRecords) {
	t.Helper()
	engine := &saveEngine{running: true, named: "old", result: orchestrator.JobResult{Known: true}}
	records := &saveRecords{log: &engine.log}
	notes := &restoreRecords{log: &engine.log}
	run := &snapshotRun{engine: engine, stack: "app", recorder: records, notes: notes, request: "request",
		restores: map[string]Restore{"db": {SnapshotID: "snap", SkipSafety: true}}}
	if runner != nil {
		runner.engine, run.runner = engine, runner
	}
	cfg := &Config{Services: map[string]*config.Service{"db": {Image: "db", Snapshot: &spec}}}
	if err := run.findRestores(context.Background(), cfg, cfg.Services, []string{"db"}); err != nil {
		t.Fatal(err)
	}
	return run, engine, notes
}

var restoreSpec = config.Snapshot{Image: "tool", Save: []string{"dump"}, Restore: []string{"load"}}

// marked reports what a later start finds.
func restoreMarked(engine *saveEngine) bool {
	return errors.Is(orchestrator.CheckSnapshotIdle(context.Background(), engine, "app", "db"), orchestrator.ErrDataUnknown)
}

func TestRestore(t *testing.T) {
	quickRuns(t)
	one := config.GracePeriod(1)
	timed := restoreSpec
	timed.Timeout = &one
	host := config.Snapshot{Host: "zfs"}
	failed := errors.New("secret text")
	done := []string{"note", "mark", "stop old", "create", "remove old", "run", "remove", "note restored", "unmark", "note done"}
	hostDone := []string{"note", "mark", "stop old", "remove old", "host run", "note restored", "unmark", "note done"}
	for name, test := range map[string]struct {
		spec    config.Snapshot
		runner  *fakeRunner
		arrange func(*saveEngine, *restoreRecords)
		state   SnapshotState // "" for a restore that succeeds
		writing bool
		log     []string
		// marked says whether the data is unknown afterwards, and started
		// whether the old container is started again.
		marked, started bool
	}{
		"restored": {spec: restoreSpec, log: done},
		"the command fails": {spec: restoreSpec, arrange: func(e *saveEngine, _ *restoreRecords) { e.result.ExitCode = 3 },
			state: SnapshotFailed, marked: true,
			log: []string{"note", "mark", "stop old", "create", "remove old", "run", "remove", "note failed"}},
		"it times out": {spec: timed, arrange: func(e *saveEngine, _ *restoreRecords) { e.block = true },
			state: SnapshotFailed, marked: true,
			log: []string{"note", "mark", "stop old", "create", "remove old", "run", "stop helper", "remove", "note failed"}},
		"the engine loses it": {spec: restoreSpec, arrange: func(e *saveEngine, _ *restoreRecords) { e.waitErr = errors.New("gone") },
			state: SnapshotUnknown, marked: true,
			log: []string{"note", "mark", "stop old", "create", "remove old", "run", "stop helper", "remove", "note unknown"}},
		"it will not stop": {spec: restoreSpec, arrange: func(e *saveEngine, _ *restoreRecords) { e.waitErr, e.stuck = errors.New("gone"), true },
			state: SnapshotUnknown, writing: true, marked: true,
			log: []string{"note", "mark", "stop old", "create", "remove old", "run", "stop helper", "note unknown running"}},
		"the note fails": {spec: restoreSpec, arrange: func(_ *saveEngine, r *restoreRecords) { r.failRestoring = true },
			state: SnapshotFailed},
		"the mark fails": {spec: restoreSpec, arrange: func(e *saveEngine, _ *restoreRecords) { e.unmarked = true },
			state: SnapshotFailed, log: []string{"note", "note abandoned"}},
		"the container stays": {spec: restoreSpec, arrange: func(e *saveEngine, _ *restoreRecords) { e.stays = true },
			state: SnapshotFailed, started: true,
			log: []string{"note", "mark", "stop old", "create", "remove old", "remove", "unmark", "note abandoned"}},
		"noting success fails": {spec: restoreSpec, arrange: func(_ *saveEngine, r *restoreRecords) { r.failRestored = true },
			state: SnapshotFailed, marked: true,
			log: []string{"note", "mark", "stop old", "create", "remove old", "run", "remove", "note failed"}},
		"already unknown": {spec: restoreSpec, arrange: func(_ *saveEngine, r *restoreRecords) { r.unknown = true },
			log: done},
		"host restored": {spec: host, runner: &fakeRunner{run: HostSucceeded}, log: hostDone},
		"host failed": {spec: host, runner: &fakeRunner{run: HostFailed}, state: SnapshotFailed, marked: true,
			log: []string{"note", "mark", "stop old", "remove old", "host run", "note failed"}},
		"host stopped is unknown data": {spec: host, runner: &fakeRunner{run: HostStopped}, state: SnapshotUnknown, marked: true,
			log: []string{"note", "mark", "stop old", "remove old", "host run", "note unknown"}},
		"host succeeded only by lookup": {spec: host, runner: &fakeRunner{runErr: failed, lookups: []HostRunState{HostSucceeded}},
			state: SnapshotUnknown, marked: true,
			log: []string{"note", "mark", "stop old", "remove old", "host run", "cancel", "lookup", "note unknown"}},
		"host never started": {spec: host, runner: &fakeRunner{run: HostNotStarted, lookups: []HostRunState{HostNotStarted}},
			state: SnapshotFailed,
			log:   []string{"note", "mark", "stop old", "remove old", "host run", "unmark", "note abandoned"}},
		"host never started, marked": {spec: host, runner: &fakeRunner{run: HostNotStarted},
			arrange: func(_ *saveEngine, r *restoreRecords) { r.unknown = true }, state: SnapshotFailed, marked: true,
			log: []string{"note", "mark", "stop old", "remove old", "host run", "note still unknown"}},
		"an error with not_started, never run": {spec: host, runner: &fakeRunner{run: HostNotStarted, runErr: failed, lookups: []HostRunState{HostNotStarted}},
			state: SnapshotFailed,
			log:   []string{"note", "mark", "stop old", "remove old", "host run", "cancel", "lookup", "unmark", "note abandoned"}},
		"an error with not_started stays unknown": {spec: host, runner: &fakeRunner{run: HostNotStarted, runErr: failed, lookups: []HostRunState{HostUnknown}},
			state: SnapshotUnknown, writing: true, marked: true},
		"host will not say": {spec: host, runner: &fakeRunner{runErr: failed, lookups: []HostRunState{HostRunning}},
			state: SnapshotUnknown, writing: true, marked: true},
	} {
		t.Run(name, func(t *testing.T) {
			run, engine, notes := restoreSetup(t, test.spec, test.runner)
			if test.arrange != nil {
				test.arrange(engine, notes)
				if notes.unknown {
					run.restoring["db"].unknown = true
				}
			}
			err := run.save(context.Background(), "db")
			if err == nil {
				err = run.created(context.Background(), "db")
			}
			var failure *SnapshotError
			switch {
			case test.state == "" && err != nil:
				t.Fatal(err)
			case test.state != "" && (!errors.As(err, &failure) || failure.State != test.state || failure.Writing != test.writing):
				t.Fatal(err)
			}
			if test.log != nil && !slices.Equal(engine.log, test.log) {
				t.Errorf("did %q, want %q", engine.log, test.log)
			}
			if test.writing {
				engine.helper = nil // the mark by itself
			}
			if got := restoreMarked(engine); got != test.marked {
				t.Error("marked:", got, engine.marker)
			}
			engine.log = nil
			if err := run.restart(context.Background()); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(engine.log, "start old") != test.started {
				t.Error("after it:", engine.log)
			}
			if got := run.recorder.(*saveRecords).restarted; (len(got) == 1) != test.started {
				t.Error("reported:", got)
			}
		})
	}
}

// Nothing restores a service the request does not name, and the current data is
// saved first: a save that fails changes nothing and starts the service.
func TestRestoreSafetySave(t *testing.T) {
	run, engine, _ := restoreSetup(t, restoreSpec, nil)
	if err := run.save(context.Background(), "web"); err != nil || len(engine.log) != 0 {
		t.Fatal(err, engine.log)
	}
	run.restoring["db"].restore.SkipSafety = false
	engine.result.ExitCode = 1
	var failure *SnapshotError
	if err := run.save(context.Background(), "db"); !errors.As(err, &failure) || failure.State != SnapshotFailed {
		t.Fatal(err)
	}
	want := []string{"record saving", "stop old", "create", "run", "remove"}
	if !slices.Equal(engine.log, want) || engine.marker != nil {
		t.Fatal(engine.log, engine.marker)
	}
	engine.log = nil
	if err := run.restart(context.Background()); err != nil || !slices.Equal(engine.log, []string{"start old"}) {
		t.Fatal(err, engine.log)
	}
}

type killed struct{}

// A process that ends at any point leaves the data marked from the moment it
// may have been touched until the restored service's mark is removed.
func TestRestoreKilled(t *testing.T) {
	quickRuns(t)
	points := []string{"restore-saved", "restore-noted", "restore-marked", "restore-stopped", "restore-removed",
		"restore-ran", "restore-restored", "restore-created", "restore-unmarked"}
	for kind, spec := range map[string]config.Snapshot{"container": restoreSpec, "host": {Host: "zfs"}} {
		for _, point := range points {
			t.Run(kind+" "+point, func(t *testing.T) {
				var runner *fakeRunner
				if spec.Host != "" {
					runner = &fakeRunner{run: HostSucceeded}
				}
				run, engine, _ := restoreSetup(t, spec, runner)
				run.restoring["db"].restore.SkipSafety = false
				if runner != nil {
					runner.run = HostSucceeded
				}
				run.step = func(at string) {
					if at == point {
						panic(killed{})
					}
				}
				func() {
					defer func() {
						if _, ok := recover().(killed); !ok {
							t.Fatal("not reached")
						}
					}()
					if err := run.save(context.Background(), "db"); err != nil {
						t.Fatal(err)
					}
					if err := run.created(context.Background(), "db"); err != nil {
						t.Fatal(err)
					}
				}()
				marked := point != "restore-saved" && point != "restore-noted" && point != "restore-unmarked"
				if got := restoreMarked(engine); got != marked {
					t.Error("marked:", got)
				}
				// Before the mark, nothing of the data has been touched.
				if !marked && point != "restore-unmarked" && slices.ContainsFunc(engine.log, func(s string) bool {
					return strings.HasPrefix(s, "remove old")
				}) {
					t.Error(engine.log)
				}
			})
		}
	}
}
