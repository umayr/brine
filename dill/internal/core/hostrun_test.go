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
)

// fakeRunner answers as it is told and notes what it was asked.
type fakeRunner struct {
	engine *saveEngine

	run       HostRunState
	runErr    error
	block     bool // Run waits for its context
	lookups   []HostRunState
	lookupErr error
	cancelErr error
	ran       HostRun
}

func (r *fakeRunner) note(what string) {
	if r.engine != nil {
		r.engine.log = append(r.engine.log, what)
	}
}
func (r *fakeRunner) Allowed(context.Context, string, string, SnapshotOperation) (bool, error) {
	return true, nil
}
func (r *fakeRunner) Run(ctx context.Context, run HostRun) (HostRunState, error) {
	r.note("host run")
	r.ran = run
	if r.block {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return r.run, r.runErr
}
func (r *fakeRunner) Lookup(context.Context, string) (HostRunState, error) {
	r.note("lookup")
	if r.lookupErr != nil {
		return "", r.lookupErr
	}
	state := r.lookups[0]
	if len(r.lookups) > 1 {
		r.lookups = r.lookups[1:]
	}
	return state, nil
}
func (r *fakeRunner) Cancel(context.Context, string) error {
	r.note("cancel")
	return r.cancelErr
}

func quickRuns(t *testing.T) {
	timeout, poll := hostStopTimeout, hostPoll
	hostStopTimeout, hostPoll = 50*time.Millisecond, time.Millisecond
	t.Cleanup(func() { hostStopTimeout, hostPoll = timeout, poll })
}

func TestStopHostRun(t *testing.T) {
	quickRuns(t)
	failed := errors.New("no")
	for name, test := range map[string]struct {
		runner  fakeRunner
		state   HostRunState
		stopped bool
	}{
		"succeeded":                  {fakeRunner{lookups: []HostRunState{HostSucceeded}}, HostSucceeded, true},
		"failed":                     {fakeRunner{lookups: []HostRunState{HostFailed}}, HostFailed, true},
		"stopped":                    {fakeRunner{lookups: []HostRunState{HostStopped}}, HostStopped, true},
		"never started":              {fakeRunner{lookups: []HostRunState{HostNotStarted}}, HostNotStarted, true},
		"unknown":                    {fakeRunner{lookups: []HostRunState{HostUnknown}}, HostUnknown, false},
		"stops after a while":        {fakeRunner{lookups: []HostRunState{HostRunning, HostRunning, HostStopped}}, HostStopped, true},
		"stays running":              {fakeRunner{lookups: []HostRunState{HostRunning}}, HostRunning, false},
		"no record":                  {fakeRunner{lookupErr: failed}, HostUnknown, false},
		"cancel fails, seen ended":   {fakeRunner{cancelErr: failed, lookups: []HostRunState{HostFailed}}, HostFailed, true},
		"cancel fails, not started?": {fakeRunner{cancelErr: failed, lookups: []HostRunState{HostNotStarted}}, HostNotStarted, false},
	} {
		if state, stopped := StopHostRun(context.Background(), &test.runner, "id"); state != test.state || stopped != test.stopped {
			t.Error(name, state, stopped)
		}
	}
}

func hostSetup(runner *fakeRunner) (*snapshotRun, *saveEngine, *saveRecords) {
	run, engine, records := saveSetup(config.Snapshot{Host: "zfs"})
	runner.engine = engine
	run.runner, run.request = runner, "request"
	return run, engine, records
}

func TestHostSnapshotSave(t *testing.T) {
	quickRuns(t)
	failed := errors.New("secret text")
	begin := []string{"record saving", "mark", "stop old", "host run"}
	then := func(more ...string) []string { return append(slices.Clone(begin), more...) }
	for name, test := range map[string]struct {
		runner fakeRunner
		state  SnapshotState // "" for saved
		// down says the run is not known to have stopped.
		down bool
		log  []string
	}{
		"succeeded": {runner: fakeRunner{run: HostSucceeded}, log: then("unmark")},
		// Taken at its word: no Cancel, no Lookup.
		"never started": {runner: fakeRunner{run: HostNotStarted}, state: SnapshotFailed, log: then("unmark")},
		"an error with not_started stays unknown": {runner: fakeRunner{run: HostNotStarted, runErr: failed, lookups: []HostRunState{HostUnknown}},
			state: SnapshotUnknown, down: true, log: then("cancel", "lookup")},
		"failed":  {runner: fakeRunner{run: HostFailed}, state: SnapshotFailed, log: then("unmark")},
		"stopped": {runner: fakeRunner{run: HostStopped}, state: SnapshotFailed, log: then("unmark")},
		"unknown, then stopped": {runner: fakeRunner{run: HostUnknown, lookups: []HostRunState{HostStopped}},
			state: SnapshotFailed, log: then("cancel", "lookup", "unmark")},
		"unknown, then succeeded": {runner: fakeRunner{run: HostUnknown, lookups: []HostRunState{HostSucceeded}},
			state: SnapshotUnknown, log: then("cancel", "lookup", "unmark")},
		"unknown for good": {runner: fakeRunner{run: HostUnknown, lookups: []HostRunState{HostUnknown}},
			state: SnapshotUnknown, down: true, log: then("cancel", "lookup")},
		"a state it may not return": {runner: fakeRunner{run: HostRunning, lookups: []HostRunState{HostFailed}},
			state: SnapshotFailed, log: then("cancel", "lookup", "unmark")},
		"run errs, then succeeded": {runner: fakeRunner{run: HostSucceeded, runErr: failed, lookups: []HostRunState{HostSucceeded}},
			state: SnapshotUnknown, log: then("cancel", "lookup", "unmark")},
		"run errs, lookup errs": {runner: fakeRunner{runErr: failed, lookupErr: failed},
			state: SnapshotUnknown, down: true, log: then("cancel", "lookup")},
		"cancel fails": {runner: fakeRunner{runErr: failed, cancelErr: failed, lookups: []HostRunState{HostNotStarted}},
			state: SnapshotUnknown, down: true, log: then("cancel", "lookup")},
	} {
		t.Run(name, func(t *testing.T) {
			run, engine, records := hostSetup(&test.runner)
			err := run.save(context.Background(), "db")
			var failure *SnapshotError
			switch {
			case test.state == "" && err != nil:
				t.Fatal(err)
			case test.state != "" && (!errors.As(err, &failure) || failure.State != test.state || failure.Writing != test.down):
				t.Fatal(err)
			}
			if !slices.Equal(engine.log, test.log) {
				t.Errorf("did %q, want %q", engine.log, test.log)
			}
			// A run not known to have stopped keeps its record "saving".
			want := []SnapshotState{SnapshotSaved}
			switch {
			case test.down:
				want = nil
			case test.state != "":
				want = []SnapshotState{test.state}
			}
			if !slices.Equal(records.states, want) || slices.Contains(records.running, true) {
				t.Error(records.states, records.running)
			}
			if (engine.marker != nil) != test.down {
				t.Error("marker:", engine.marker)
			}
			engine.log = nil
			if err := run.restart(context.Background()); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(engine.log, "start old") == test.down {
				t.Error("after it:", engine.log)
			}
			if (len(records.restarted) == 1) == test.down {
				t.Error("reported:", records.restarted)
			}
			if test.runner.ran != (HostRun{ID: "id1", SnapshotID: "id1", RequestID: "request", Name: "zfs",
				Stack: "app", Service: "db", Operation: SnapshotOperationSave}) {
				t.Error(test.runner.ran)
			}
		})
	}
}

// What a person reads of a host run calls it a host command and names it.
func TestHostRunText(t *testing.T) {
	quickRuns(t)
	for name, runner := range map[string]fakeRunner{
		"failed":        {run: HostFailed},
		"never started": {run: HostNotStarted},
		"still running": {run: HostUnknown, lookups: []HostRunState{HostUnknown}},
	} {
		run, _, _ := hostSetup(&runner)
		err := run.save(context.Background(), "db")
		if err == nil || !strings.Contains(err.Error(), `host command "zfs"`) || strings.Contains(err.Error(), "container") {
			t.Error(name, err)
		}
	}
	restore, _, _ := restoreSetup(t, config.Snapshot{Host: "zfs"}, &fakeRunner{run: HostFailed})
	err := restore.save(context.Background(), "db")
	if err == nil || err.Error() != `the restore of service "db" failed: host command "zfs" failed` {
		t.Error(err)
	}
}

func TestHostSnapshotTimeoutCancelAndMarker(t *testing.T) {
	quickRuns(t)
	one := config.GracePeriod(1)
	run, _, records := hostSetup(&fakeRunner{block: true, lookups: []HostRunState{HostSucceeded}})
	run.needs["db"].spec.Timeout = &one
	if err := run.save(context.Background(), "db"); err == nil || !slices.Equal(records.states, []SnapshotState{SnapshotFailed}) {
		t.Fatal("a timeout:", err, records.states)
	}

	// A cancelled request never starts the command.
	runner := &fakeRunner{run: HostSucceeded, lookups: []HostRunState{HostNotStarted}}
	run, engine, records := hostSetup(runner)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := run.save(ctx, "db"); err == nil || slices.Contains(engine.log, "host run") ||
		!slices.Equal(records.states, []SnapshotState{SnapshotFailed}) {
		t.Fatal("cancelled:", err, engine.log, records.states)
	}

	run, engine, records = hostSetup(&fakeRunner{run: HostSucceeded})
	engine.unmarked = true
	if err := run.save(context.Background(), "db"); err == nil || !engine.running ||
		!slices.Equal(engine.log, []string{"record saving"}) || !slices.Equal(records.states, []SnapshotState{SnapshotFailed}) {
		t.Fatal("no marker:", err, engine.log, records.states)
	}

	// A marker an earlier save left.
	for name, test := range map[string]struct {
		lookups []HostRunState
		want    []string
		fails   bool
	}{
		"ended":   {[]HostRunState{HostFailed}, []string{"lookup", "unmark", "record saving"}, false},
		"running": {[]HostRunState{HostRunning, HostStopped}, []string{"lookup", "cancel", "lookup", "unmark"}, false},
		"unknown": {[]HostRunState{HostUnknown}, []string{"lookup", "cancel", "lookup"}, true},
	} {
		run, engine, _ := hostSetup(&fakeRunner{run: HostSucceeded, lookups: test.lookups})
		engine.marker = map[string]string{orchestrator.JobStackLabel: "app", orchestrator.JobNameLabel: "snapshot:db",
			orchestrator.SnapshotRunLabel: "earlier"}
		err := run.save(context.Background(), "db")
		if (err != nil) != test.fails || errors.Is(err, orchestrator.ErrStillWriting) != test.fails ||
			len(engine.log) < len(test.want) || !slices.Equal(engine.log[:len(test.want)], test.want) {
			t.Error(name, err, engine.log)
		}
	}
}

// The marker is what refuses a start to what has no runner and no records, as
// the dill command.
func TestCheckSnapshotIdleMarker(t *testing.T) {
	engine := &saveEngine{marker: map[string]string{orchestrator.JobStackLabel: "app", orchestrator.JobNameLabel: "snapshot:db",
		orchestrator.SnapshotRunLabel: "run1", orchestrator.SnapshotHostLabel: "zfs"}}
	err := orchestrator.CheckSnapshotIdle(context.Background(), engine, "app", "db")
	if !errors.Is(err, orchestrator.ErrSnapshotRunning) {
		t.Fatal(err)
	}
	for _, want := range []string{"zfs", "run1", "volume rm " + orchestrator.SnapshotContainerName("app", "db")} {
		if !strings.Contains(err.Error(), want) {
			t.Error(want, "missing from", err)
		}
	}
	// Another stack's volume of that name is not this one's.
	if err := orchestrator.CheckSnapshotIdle(context.Background(), engine, "other", "db"); err != nil {
		t.Fatal(err)
	}
}
