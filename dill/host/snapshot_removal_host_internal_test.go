//go:build linux || darwin

package host

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// hostRemovals is removingEngine with the marker of a host command, and the
// runner of the host.
type hostRemovals struct {
	*removingEngine
	marker map[string]string

	refused           bool
	allowErr          error
	state, lookup     HostRunState
	runErr, lookupErr error
	ran               []HostRun
	cancelled         []string
	// marked is what the marker said while the first command ran.
	marked map[string]string
}

func (e *hostRemovals) InspectVolume(ctx context.Context, name string) (*orchestrator.VolumeInfo, error) {
	if name != orchestrator.RemovalMarkerName("app", "db") {
		return e.removingEngine.InspectVolume(ctx, name)
	}
	if e.marker == nil {
		return nil, nil
	}
	return &orchestrator.VolumeInfo{Name: name, Labels: e.marker}, nil
}
func (e *hostRemovals) CreateSnapshotMarker(_ context.Context, name string, labels map[string]string) error {
	if name != orchestrator.RemovalMarkerName("app", "db") || e.marker != nil {
		return errors.New("not to be made: " + name)
	}
	e.marker = labels
	return nil
}
func (e *hostRemovals) RemoveSnapshotMarker(_ context.Context, name string) error {
	if name == orchestrator.RemovalMarkerName("app", "db") {
		e.marker = nil
	}
	return nil
}
func (e *hostRemovals) Allowed(_ context.Context, _, _ string, op SnapshotOperation) (bool, error) {
	return op == SnapshotOperationRemove && !e.refused, e.allowErr
}
func (e *hostRemovals) Run(_ context.Context, run HostRun) (HostRunState, error) {
	e.ran = append(e.ran, run)
	if e.marked == nil {
		e.marked = e.marker
	}
	return e.state, e.runErr
}
func (e *hostRemovals) Lookup(context.Context, string) (HostRunState, error) {
	return e.lookup, e.lookupErr
}
func (e *hostRemovals) Cancel(_ context.Context, id string) error {
	e.cancelled = append(e.cancelled, id)
	return nil
}

// hostRemovingRun is removingRun of a block that names a host command.
func hostRemovingRun(t *testing.T, records ...SnapshotRecord) (*applyRun, context.Context, *hostRemovals) {
	a, ctx, containers := removingRun(t)
	a.ev.cfg.Services["db"].Snapshot = &config.Snapshot{Host: "zfs", RemoveHost: true, Keep: config.SnapshotKeep{Count: 1}}
	for i := range records {
		records[i].Host = "zfs"
	}
	writeRecords(t, a, records...)
	e := &hostRemovals{removingEngine: containers, state: HostSucceeded}
	a.h.snapshots = e
	return a, ctx, e
}

func hostRemoval(t *testing.T, a *applyRun, ctx context.Context, e *hostRemovals, request string) []SnapshotRemoval {
	t.Helper()
	next := &applyRun{h: a.h, stack: a.stack, engineID: a.engineID, out: newEmitter(request, nil), byKey: map[string]*item{},
		ev: a.ev, timeout: a.timeout, req: ApplyRequest{RequestID: strings.Repeat(request, 32), Request: a.req.Request}}
	file, err := a.h.readSnapshots("DAEMON", "app")
	if err != nil {
		t.Fatal(err)
	}
	var found observed
	if err := a.h.observeRemovals(ctx, e, "app", a.ev.cfg, file, &found); err != nil {
		t.Fatal(err)
	}
	next.removals = planRemovals(a.ev.cfg, a.req.Request, nil, found, snap("z", 9, "").Created)
	next.removeSnapshots(ctx, e)
	a.items, a.failure = next.items, next.failure
	return next.removals
}

// How each answer of the runner is recorded, and what keeps the marker.
func TestRemoveHostSnapshotEnds(t *testing.T) {
	no := errors.New("secret text")
	for name, test := range map[string]struct {
		state, lookup     HostRunState
		runErr, lookupErr error
		was               SnapshotState
		record            SnapshotState
		result            ResourceState
		text              string
	}{
		"succeeded":              {state: HostSucceeded, record: SnapshotRemoved, result: ResourceDone},
		"failed":                 {state: HostFailed, record: SnapshotRemoveFailed, result: ResourceFailed, text: "failed"},
		"stopped":                {state: HostStopped, record: SnapshotRemoveFailed, result: ResourceFailed, text: "without a result"},
		"not started":            {state: HostNotStarted, record: SnapshotExpired, result: ResourceKept, text: "never started"},
		"retry, not started":     {state: HostNotStarted, was: SnapshotRemoveFailed, record: SnapshotRemoveFailed, result: ResourceKept},
		"error, never started":   {runErr: no, lookup: HostNotStarted, record: SnapshotExpired, result: ResourceKept},
		"error, succeeded":       {runErr: no, lookup: HostSucceeded, record: SnapshotRemoved, result: ResourceDone},
		"error, failed":          {runErr: no, lookup: HostFailed, record: SnapshotRemoveFailed, result: ResourceFailed},
		"unknown, then stopped":  {state: HostUnknown, lookup: HostStopped, record: SnapshotRemoveFailed, result: ResourceFailed},
		"unknown for good":       {state: HostUnknown, lookup: HostUnknown, record: SnapshotRemoving, result: ResourceUnknown, text: "volume rm"},
		"error, no record of it": {runErr: no, lookupErr: no, record: SnapshotRemoving, result: ResourceUnknown},
	} {
		first, next := snap("a", 1, SnapshotExpired), SnapshotExpired
		if test.was != "" {
			first.State, next = test.was, SnapshotSaved
		}
		a, ctx, e := hostRemovingRun(t, first, snap("b", 2, next), snap("c", 3, SnapshotSaved))
		e.state, e.lookup, e.runErr, e.lookupErr = test.state, test.lookup, test.runErr, test.lookupErr
		hostRemoval(t, a, ctx, e, "1")
		r := itemOf(a, "a")
		if got := states(t, a)["a"]; got != test.record || r.State != test.result || r.Stopped != (test.result != ResourceUnknown) {
			t.Errorf("%s: %s %+v", name, got, r)
		}
		if !strings.Contains(r.Detail, test.text) || strings.Contains(r.Detail, "secret") {
			t.Error(name, r.Detail)
		}
		if (e.marker != nil) != (test.result == ResourceUnknown) {
			t.Error(name, "marker:", e.marker)
		}
		want := HostRun{ID: e.marked[orchestrator.SnapshotRunLabel], SnapshotID: "a", RequestID: strings.Repeat("1", 32),
			Name: "zfs", Stack: "app", Service: "db", Operation: SnapshotOperationRemove}
		if len(e.ran) == 0 || e.ran[0] != want || e.marked[orchestrator.SnapshotOperationLabel] != "remove" {
			t.Error(name, e.ran, e.marked)
		}
		if test.was == "" && test.result != ResourceDone && (len(e.ran) != 1 || states(t, a)["b"] != SnapshotExpired) {
			t.Error(name, "went on:", e.ran, states(t, a))
		}
	}
}

// A runner that does not take "remove" removes nothing and fails nothing.
func TestRemoveHostSnapshotNotAllowed(t *testing.T) {
	for name, test := range map[string]struct {
		set func(*applyRun, *hostRemovals)
		why string
	}{
		"refused":   {func(_ *applyRun, e *hostRemovals) { e.refused = true }, "not allowed"},
		"error":     {func(_ *applyRun, e *hostRemovals) { e.allowErr = errors.New("unknown operation") }, "could not check"},
		"no runner": {func(a *applyRun, _ *hostRemovals) { a.h.snapshots = nil }, "runs no host commands"},
	} {
		a, ctx, e := hostRemovingRun(t, snap("a", 1, SnapshotExpired), snap("b", 2, SnapshotSaved))
		test.set(a, e)
		got := hostRemoval(t, a, ctx, e, "1")
		if len(got) != 1 || got[0].Snapshots != nil || !strings.Contains(got[0].Why, test.why) {
			t.Error(name, got)
		}
		if len(e.ran) != 0 || len(a.items) != 0 || a.failure != nil || states(t, a)["a"] != SnapshotExpired {
			t.Error(name, e.ran, a.items, a.failure)
		}
	}
}

// What a request killed at each step leaves, and the next one after it.
func TestRemoveHostSnapshotKilled(t *testing.T) {
	killed := strings.Repeat("7", 32)
	for name, test := range map[string]struct {
		state    SnapshotState
		unmarked bool
		// proven is what the runner can say; "" is that it has no record.
		proven HostRunState
		// record is after the next request, asked whether it asked the runner.
		record SnapshotState
		asked  bool
	}{
		"after the marker":                   {state: SnapshotExpired, record: SnapshotRemoved},
		"after the record, never sent":       {state: SnapshotRemoving, proven: HostNotStarted, record: SnapshotRemoved, asked: true},
		"after the record, no record of run": {state: SnapshotRemoving, record: SnapshotRemoving, asked: true},
		"while running":                      {state: SnapshotRemoving, proven: HostStopped, record: SnapshotRemoved, asked: true},
		"still running":                      {state: SnapshotRemoving, proven: HostUnknown, record: SnapshotRemoving, asked: true},
		"after the record of end":            {state: SnapshotRemoved, record: SnapshotRemoved},
		"after the record of failure":        {state: SnapshotRemoveFailed, record: SnapshotRemoved},
		"after the record, marker removed":   {state: SnapshotRemoving, unmarked: true, record: SnapshotRemoved},
	} {
		first := snap("a", 1, test.state)
		first.RemoveRequestID = killed
		// x is another to remove, so that the request has one to run for.
		a, ctx, e := hostRemovingRun(t, snap("x", 0, SnapshotExpired), first, snap("b", 2, SnapshotSaved))
		if !test.unmarked {
			e.marker = map[string]string{orchestrator.JobStackLabel: "app", orchestrator.JobNameLabel: "snapshot:db",
				orchestrator.SnapshotOperationLabel: "remove", orchestrator.SnapshotRunLabel: "run7",
				orchestrator.SnapshotRequestLabel: killed, orchestrator.SnapshotIDLabel: "a", orchestrator.SnapshotHostLabel: "zfs"}
		}
		e.lookup = test.proven
		if test.proven == "" {
			e.lookupErr = errors.New("no record")
		}
		hostRemoval(t, a, ctx, e, "1")
		if got := states(t, a)["a"]; got != test.record {
			t.Errorf("%s: %s %+v", name, got, itemOf(a, "a"))
		}
		if slices.Contains(e.cancelled, "run7") != test.asked {
			t.Error(name, "cancelled:", e.cancelled)
		}
		stuck := test.record == SnapshotRemoving
		if (e.marker != nil) != stuck || stuck && len(e.ran) != 0 {
			t.Error(name, e.marker, e.ran)
		}
		if stuck && !strings.Contains(itemOf(a, "a").Detail, "volume rm") {
			t.Error(name, itemOf(a, "a").Detail)
		}
	}
}

// Only a snapshot saved under the name the block has now is removed.
func TestRemoveHostSnapshotPlace(t *testing.T) {
	old := snap("a", 1, SnapshotExpired)
	old.Place = ""
	a, ctx, e := hostRemovingRun(t, old, snap("b", 2, SnapshotSaved))
	got := hostRemoval(t, a, ctx, e, "1")
	if got[0].Snapshots != nil || got[0].Why != whyElsewhere || len(e.ran) != 0 {
		t.Fatal(got, e.ran)
	}
	id, err := (&snapshotRecords{a: a}).Saving("db", "sha256:one")
	if err != nil {
		t.Fatal(err)
	}
	file, err := a.h.readSnapshots("DAEMON", "app")
	if err != nil || file.Records[2].ID != id || file.Records[2].Place == "" || file.Records[2].Place != a.h.place(a.ev.cfg, "app", "db") {
		t.Fatal(file.Records, err)
	}
}

// The marker can be lost, as to a volume prune: the record names the run, and
// only one the runner says is running holds anything back.
func TestSettleHostRemovalWithoutItsMarker(t *testing.T) {
	quick := strings.Repeat("7", 32)
	for name, test := range map[string]struct {
		lookup HostRunState
		record SnapshotState
	}{
		"succeeded":       {lookup: HostSucceeded, record: SnapshotRemoved},
		"never started":   {lookup: HostNotStarted, record: SnapshotRemoveFailed},
		"stopped":         {lookup: HostStopped, record: SnapshotRemoveFailed},
		"unknown":         {lookup: HostUnknown, record: SnapshotRemoveFailed},
		"no record of it": {record: SnapshotRemoveFailed},
	} {
		first := snap("a", 1, SnapshotRemoving)
		first.RemoveRequestID = quick
		a, ctx, e := hostRemovingRun(t, first, snap("b", 2, SnapshotSaved))
		e.lookup = test.lookup
		if test.lookup == "" {
			e.lookupErr = errors.New("no")
		}
		err := core.SettleRemoval(ctx, e, e, &snapshotRecords{a: a}, "app", "db")
		if err != nil || states(t, a)["a"] != test.record {
			t.Error(name, err, states(t, a))
		}
		if !slices.Equal(e.cancelled, []string{core.RemovalRunID(quick, "db", "a")}) {
			t.Error(name, e.cancelled)
		}
	}
}

// One that had succeeded is removed, and is not run again.
func TestRemoveHostSnapshotAlreadyDone(t *testing.T) {
	first := snap("a", 1, SnapshotRemoving)
	first.RemoveRequestID = strings.Repeat("7", 32)
	a, ctx, e := hostRemovingRun(t, first, snap("b", 2, SnapshotSaved))
	e.lookup = HostSucceeded
	hostRemoval(t, a, ctx, e, "1")
	if r := itemOf(a, "a"); r.State != ResourceDone || !r.Stopped || len(e.ran) != 0 || states(t, a)["a"] != SnapshotRemoved {
		t.Fatalf("%+v %v %v", r, e.ran, states(t, a))
	}
}
