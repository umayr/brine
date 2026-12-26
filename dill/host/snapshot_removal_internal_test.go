//go:build linux || darwin

package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// removingEngine runs remove commands. A command exits with what exits says for
// its snapshot, and 0 otherwise.
type removingEngine struct {
	*markEngine
	exits                        map[string]int64
	pullErr, createErr, startErr error
	waitErr                      error
	noImage                      bool
	removeErr, probeErr          error
	probed                       []*config.Service
	ran                          []string // the snapshot IDs of the commands started
	spec                         orchestrator.JobSpec
	network                      string // the one that was made
	// onStart is called as a command starts.
	onStart func(id string)
}

func (e *removingEngine) ProbeService(_ context.Context, _ string, svc *config.Service, _ string, _ orchestrator.StartOptions) error {
	e.probed = append(e.probed, svc)
	return e.probeErr
}
func (e *removingEngine) RemoveJob(ctx context.Context, id string) error {
	if e.removeErr != nil {
		return e.removeErr
	}
	return e.markEngine.RemoveJob(ctx, id)
}
func (e *removingEngine) ImageExists(context.Context, string, string) (bool, error) {
	return !e.noImage, nil
}
func (e *removingEngine) PullImage(context.Context, string, orchestrator.PullOptions, io.Writer) error {
	return e.pullErr
}
func (e *removingEngine) InspectVolume(ctx context.Context, name string) (*orchestrator.VolumeInfo, error) {
	if strings.HasPrefix(name, "dill-snapshot-") {
		return e.markEngine.InspectVolume(ctx, name)
	}
	return nil, nil
}
func (e *removingEngine) EnsureNetwork(_ context.Context, name string) error {
	e.network = name
	return nil
}
func (e *removingEngine) CreateJob(_ context.Context, spec orchestrator.JobSpec) (string, error) {
	if e.createErr != nil {
		return "", e.createErr
	}
	if spec.Network != e.network {
		return "", errors.New("no such network")
	}
	e.spec = spec
	e.container = &orchestrator.JobState{ID: "helper", Created: true, Labels: spec.Labels}
	return "helper", nil
}
func (e *removingEngine) snapshot() string {
	for _, v := range e.spec.Env {
		if id, ok := strings.CutPrefix(v, "DILL_SNAPSHOT_ID="); ok {
			return id
		}
	}
	return ""
}
func (e *removingEngine) StartJob(context.Context, string) error {
	if e.startErr != nil {
		return e.startErr
	}
	e.ran = append(e.ran, e.snapshot())
	e.container.Created, e.container.Running = false, true
	if e.onStart != nil {
		e.onStart(e.snapshot())
	}
	return nil
}
func (e *removingEngine) WaitJob(ctx context.Context, _ string) (orchestrator.JobResult, error) {
	if e.waitErr != nil {
		return orchestrator.JobResult{}, e.waitErr
	}
	if ctx.Err() != nil {
		return orchestrator.JobResult{}, ctx.Err()
	}
	e.container.Running, e.container.Exited = false, true
	return orchestrator.JobResult{Known: true, ExitCode: e.exits[e.snapshot()]}, nil
}

// removingRun is a request with RemoveSnapshots of a recipe that keeps one
// snapshot of db, with these records.
func removingRun(t *testing.T, records ...SnapshotRecord) (*applyRun, context.Context, *removingEngine) {
	a, ctx := leftoverRun(t)
	a.ev.cfg.Services["db"] = &config.Service{Image: "app",
		Snapshot: &config.Snapshot{Image: "tool", Save: []string{"save"}, Remove: []string{"forget"}, Keep: config.SnapshotKeep{Count: 1}}}
	a.req.Request = Request{Action: Up, RemoveSnapshots: true}
	a.timeout = time.Minute
	writeRecords(t, a, records...)
	return a, ctx, &removingEngine{markEngine: &markEngine{}, exits: map[string]int64{}}
}

// here stands for the place the block saves to now.
const here = "here"

func writeRecords(t *testing.T, a *applyRun, records ...SnapshotRecord) {
	t.Helper()
	records = slices.Clone(records)
	for i := range records {
		if records[i].Place == here {
			records[i].Place = a.h.place(a.ev.cfg, a.stack, "db")
		}
	}
	if err := (&snapshotRecords{a: a}).change(func(f *snapshotFile) { f.Records = records }); err != nil {
		t.Fatal(err)
	}
}

// snap is a record of db made n hours after the first.
func snap(id string, n int, state SnapshotState) SnapshotRecord {
	return SnapshotRecord{ID: id, Service: "db", State: state, Kind: SnapshotUpdate, ImageID: "sha256:" + id, Place: here,
		Created: time.Date(2026, 1, 1, n, 0, 0, 0, time.UTC), RequestID: strings.Repeat("9", 32)}
}

// planned is what the plan of the run's request lists, from its records.
func planned(t *testing.T, a *applyRun, ctx context.Context, engine *removingEngine) []SnapshotRemoval {
	t.Helper()
	file, err := a.h.readSnapshots("DAEMON", "app")
	if err != nil {
		t.Fatal(err)
	}
	var found observed
	if err := a.h.observeRemovals(ctx, engine, "app", a.ev.cfg, file, &found); err != nil {
		t.Fatal(err)
	}
	return planRemovals(a.ev.cfg, a.req.Request, nil, found, time.Now())
}

func ids(removal SnapshotRemoval) []string {
	var out []string
	for _, s := range removal.Snapshots {
		out = append(out, s.ID)
	}
	return out
}

func states(t *testing.T, a *applyRun) map[string]SnapshotState {
	t.Helper()
	file, err := a.h.readSnapshots("DAEMON", "app")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]SnapshotState{}
	for _, r := range file.Records {
		out[r.ID] = r.State
	}
	return out
}

// remove is one request: it plans, and removes what was planned.
func removal(t *testing.T, a *applyRun, ctx context.Context, engine *removingEngine, request string) []SnapshotRemoval {
	t.Helper()
	next := &applyRun{h: a.h, stack: a.stack, engineID: a.engineID, out: newEmitter(request, nil), byKey: map[string]*item{},
		ev: a.ev, timeout: a.timeout, req: ApplyRequest{RequestID: strings.Repeat(request, 32), Request: a.req.Request}}
	next.removals = planned(t, next, ctx, engine)
	next.removeSnapshots(ctx, engine)
	a.items, a.failure = next.items, next.failure
	return next.removals
}

func itemOf(a *applyRun, id string) ResourceResult {
	for _, it := range a.items {
		if it.res.Resource.Name == id {
			return it.res
		}
	}
	return ResourceResult{}
}

func TestRemoveRefusal(t *testing.T) {
	t.Parallel()
	good := func() []SnapshotRecord {
		return []SnapshotRecord{snap("old", 1, SnapshotExpired), snap("new", 2, SnapshotSaved)}
	}
	if why := removeRefusal(good(), "old", here, nil, []string{"old"}); why != "" {
		t.Fatal(why)
	}
	retry := good()
	retry[0].State = SnapshotRemoveFailed
	if why := removeRefusal(retry, "old", here, nil, []string{"old"}); why != "" {
		t.Fatal(why)
	}
	for name, test := range map[string]struct {
		change       func(r []SnapshotRecord)
		id           string
		held, listed []string
		want         string
	}{
		"no record":     {id: "other", want: "no record"},
		"saved":         {change: func(r []SnapshotRecord) { r[0].State = SnapshotSaved }, want: "not expired"},
		"unknown":       {change: func(r []SnapshotRecord) { r[0].State = SnapshotUnknown }, want: "not expired"},
		"removed":       {change: func(r []SnapshotRecord) { r[0].State = SnapshotRemoved }, want: "not expired"},
		"removing":      {change: func(r []SnapshotRecord) { r[0].State = SnapshotRemoving }, want: "not expired"},
		"held":          {held: []string{"old"}, want: "restore may need"},
		"not listed":    {listed: []string{}, want: "did not list"},
		"newest":        {change: func(r []SnapshotRecord) { r[1].State = SnapshotFailed }, want: "no newer"},
		"newer expired": {change: func(r []SnapshotRecord) { r[1].State = SnapshotExpired }, want: "no newer"},
		"other kind":    {change: func(r []SnapshotRecord) { r[1].Kind = SnapshotSafety }, want: "no newer"},
		"other service": {change: func(r []SnapshotRecord) { r[1].Service = "web" }, want: "no newer"},
		"no place":      {change: func(r []SnapshotRecord) { r[0].Place = "" }, want: "not recorded"},
		"other place":   {change: func(r []SnapshotRecord) { r[0].Place = "there" }, want: "changed"},
		"newer is away": {change: func(r []SnapshotRecord) { r[1].Place = "there" }, want: "no newer"},
	} {
		records := good()
		if test.change != nil {
			test.change(records)
		}
		listed := test.listed
		if listed == nil {
			listed = []string{"old"}
		}
		id := test.id
		if id == "" {
			id = "old"
		}
		if why := removeRefusal(records, id, here, test.held, listed); !strings.Contains(why, test.want) {
			t.Error(name, why)
		}
	}
}

// Without the field nothing is listed, so the digest holds nothing of the
// removals, and nothing of a recipe without a remove command changes.
func TestPlanRemovals(t *testing.T) {
	t.Parallel()
	a, ctx, engine := removingRun(t, snap("a", 1, SnapshotSaved), snap("b", 2, SnapshotSaved))
	got := planned(t, a, ctx, engine)
	want := []RemovableSnapshot{{ID: "a", Kind: SnapshotUpdate, Created: snap("a", 1, "").Created, ImageID: "sha256:a"}}
	if len(got) != 1 || got[0].Service != "db" || !slices.Equal(got[0].Snapshots, want) || got[0].Why != "" || got[0].Waiting != 0 {
		t.Fatalf("%+v", got)
	}
	a.req.Request.RemoveSnapshots = false
	got = planned(t, a, ctx, engine)
	if len(got) != 1 || got[0].Snapshots != nil || got[0].Waiting != 1 || removalDigest(got) != nil {
		t.Fatalf("%+v", got)
	}
	if data, err := json.Marshal(a.req.Request); err != nil || strings.Contains(string(data), "RemoveSnapshots") {
		t.Fatal(string(data), err)
	}
	a.req.Request.RemoveSnapshots = true

	// A save of this request expires the newest, which the plan shows. Run
	// without that save, it stays.
	writeRecords(t, a, snap("a", 1, SnapshotSaved))
	file, _ := a.h.readSnapshots("DAEMON", "app")
	place := a.h.place(a.ev.cfg, "app", "db")
	found := observed{history: file.Records, removals: map[string]removalSeen{"db": {place: place}}}
	got = planRemovals(a.ev.cfg, a.req.Request, []SnapshotStep{{Service: "db", Action: SnapshotSave}}, found, time.Now())
	if !slices.Equal(ids(got[0]), []string{"a"}) {
		t.Fatalf("%+v", got)
	}
	a.removals = got
	a.removeSnapshots(ctx, engine)
	if len(engine.ran) != 0 || states(t, a)["a"] != SnapshotSaved || itemOf(a, "a").State != ResourceKept {
		t.Fatal(engine.ran, states(t, a), itemOf(a, "a"))
	}

	// An age limit passed between two plans changes what the digest holds.
	age := config.GracePeriod(3600)
	a.ev.cfg.Services["db"].Snapshot.Keep = config.SnapshotKeep{Age: &age}
	now := time.Now()
	found.history = []SnapshotRecord{{ID: "a", Service: "db", State: SnapshotSaved, Place: place, Created: now.Add(-59 * time.Minute)},
		{ID: "b", Service: "db", State: SnapshotSaved, Place: place, Created: now}}
	before := removalDigest(planRemovals(a.ev.cfg, a.req.Request, nil, found, now))
	after := removalDigest(planRemovals(a.ev.cfg, a.req.Request, nil, found, now.Add(2*time.Minute)))
	if before != nil || len(after["db"]) != 1 {
		t.Fatal(before, after)
	}

	// A recipe without a remove command has no entry.
	a.ev.cfg.Services["db"].Snapshot.Remove = nil
	if got := planRemovals(a.ev.cfg, a.req.Request, nil, found, now); got != nil {
		t.Fatalf("%+v", got)
	}
}

func TestPlanRemovalsWhy(t *testing.T) {
	t.Parallel()
	a, ctx, engine := removingRun(t, snap("a", 1, SnapshotSaved), snap("b", 2, SnapshotSaved))
	check := func(name, why string) {
		t.Helper()
		got := planned(t, a, ctx, engine)
		if len(got) != 1 || got[0].Why != why || (got[0].Snapshots == nil) != (why != "") {
			t.Errorf("%s: %+v", name, got)
		}
	}
	marker := func(operation string) map[string]string {
		return map[string]string{orchestrator.JobStackLabel: "app", orchestrator.JobNameLabel: "snapshot:db",
			orchestrator.SnapshotOperationLabel: operation}
	}
	engine.marker = marker("restore")
	check("mark", whyMarked)
	engine.marker = marker("")
	check("a mark that says nothing", whyMarked)
	engine.marker = nil
	engine.container = &orchestrator.JobState{ID: "helper", Running: true, Labels: marker("")}
	check("save container", whySaving)
	// A removal left running is told to stop by the request that goes on.
	engine.container = &orchestrator.JobState{ID: "helper", Running: true, Labels: marker("remove")}
	check("removal", "")
	engine.container = nil

	// The note of a restore is enough, marked or not.
	records := &snapshotRecords{a: a}
	if err := records.change(func(f *snapshotFile) { f.Restores = map[string]*restoreNote{"db": {SnapshotID: "b"}} }); err != nil {
		t.Fatal(err)
	}
	check("note", whyMarked)
	if err := records.Created("db"); err != nil {
		t.Fatal(err)
	}
	a.req.Request.Restore = map[string]string{"db": "b"}
	check("restoring", whyRestoring)
	a.req.Request.Restore = nil
	a.ev.cfg.Services["web"] = &config.Service{Image: "web"}
	a.req.Request.Services = []string{"web"}
	check("not deployed", whyNotAsked)
}

// Twelve expired, and the oldest cannot be removed.
func TestRemoveSnapshotsLimitAndRetry(t *testing.T) {
	t.Parallel()
	var all []SnapshotRecord
	for i := 1; i <= 13; i++ {
		all = append(all, snap(fmt.Sprintf("s%02d", i), i, SnapshotSaved))
	}
	for i := range all[:12] {
		all[i].State = SnapshotExpired
	}
	a, ctx, engine := removingRun(t, all...)
	engine.exits["s01"] = 3

	got := removal(t, a, ctx, engine, "1")
	if len(got[0].Snapshots) != 10 || got[0].Snapshots[0].ID != "s01" || got[0].Waiting != 2 {
		t.Fatalf("%+v", got)
	}
	if !slices.Equal(engine.ran, []string{"s01"}) || states(t, a)["s01"] != SnapshotRemoveFailed || states(t, a)["s02"] != SnapshotExpired {
		t.Fatal("went on after a failure:", engine.ran, states(t, a))
	}
	if r := itemOf(a, "s01"); r.State != ResourceFailed || r.Reason != ReasonSnapshotFailed || !r.Stopped || !strings.Contains(r.Detail, "exited 3") {
		t.Fatalf("%+v", r)
	}
	if r := itemOf(a, "s02"); r.State != ResourceKept || r.Verb != VerbRemove || r.Detail != afterFailure {
		t.Fatalf("%+v", r)
	}

	// The one that failed now waits behind the others.
	engine.ran = nil
	got = removal(t, a, ctx, engine, "2")
	if !slices.Equal(ids(got[0]), []string{"s02", "s03", "s04", "s05", "s06", "s07", "s08", "s09", "s10", "s11"}) || got[0].Waiting != 2 {
		t.Fatalf("%+v", got)
	}
	if !slices.Equal(engine.ran, ids(got[0])) || states(t, a)["s11"] != SnapshotRemoved || itemOf(a, "s02").State != ResourceDone {
		t.Fatal(engine.ran, states(t, a))
	}

	engine.ran = nil
	got = removal(t, a, ctx, engine, "3")
	if !slices.Equal(ids(got[0]), []string{"s12", "s01"}) || !got[0].Snapshots[1].Retry || got[0].Snapshots[0].Retry {
		t.Fatalf("%+v", got)
	}
	if states(t, a)["s12"] != SnapshotRemoved || states(t, a)["s01"] != SnapshotRemoveFailed || states(t, a)["s13"] != SnapshotSaved {
		t.Fatal(states(t, a))
	}
	delete(engine.exits, "s01")
	removal(t, a, ctx, engine, "4")
	if states(t, a)["s01"] != SnapshotRemoved {
		t.Fatal(states(t, a))
	}
}

// How each way a command can end is recorded.
func TestRemoveSnapshotEnds(t *testing.T) {
	t.Parallel()
	no := errors.New("no")
	for name, test := range map[string]struct {
		set     func(*removingEngine)
		was     SnapshotState
		record  SnapshotState
		state   ResourceState
		stopped bool
	}{
		"removed": {set: func(*removingEngine) {}, record: SnapshotRemoved, state: ResourceDone, stopped: true},
		"storage not mounted": {set: func(e *removingEngine) {
			e.probeErr = &orchestrator.StorageError{Failures: []orchestrator.StorageFailure{{Detail: "has no .dill-storage"}}}
		}, record: SnapshotExpired, state: ResourceKept, stopped: true},
		"never started, stays": {set: func(e *removingEngine) { e.startErr, e.removeErr = no, no }, record: SnapshotRemoving, state: ResourceUnknown},
		"no image":             {set: func(e *removingEngine) { e.noImage, e.pullErr = true, no }, record: SnapshotExpired, state: ResourceKept, stopped: true},
		"not created":          {set: func(e *removingEngine) { e.createErr = no }, record: SnapshotExpired, state: ResourceKept, stopped: true},
		"never started":        {set: func(e *removingEngine) { e.startErr = no }, record: SnapshotExpired, state: ResourceKept, stopped: true},
		"retry, never started": {set: func(e *removingEngine) { e.startErr = no }, was: SnapshotRemoveFailed, record: SnapshotRemoveFailed, state: ResourceKept, stopped: true},
		"no answer, stopped":   {set: func(e *removingEngine) { e.waitErr = no }, record: SnapshotRemoveFailed, state: ResourceFailed, stopped: true},
		"no answer, still on":  {set: func(e *removingEngine) { e.waitErr, e.stuck = no, true }, record: SnapshotRemoving, state: ResourceUnknown},
	} {
		// b is the next one. A retry comes after those never tried, so there b
		// is not one.
		first, next := snap("a", 1, SnapshotExpired), SnapshotExpired
		if test.was != "" {
			first.State, next = test.was, SnapshotSaved
		}
		a, ctx, engine := removingRun(t, first, snap("b", 2, next), snap("c", 3, SnapshotSaved))
		// The backups mount expects a marker.
		spec := a.ev.cfg.Services["db"].Snapshot
		spec.Mounts = []json.RawMessage{json.RawMessage(`{"type":"bind","source":"/backups","target":"/b","expect":{"id":"nas","file":".dill-storage"}}`)}
		writeRecords(t, a, first, snap("b", 2, next), snap("c", 3, SnapshotSaved))
		test.set(engine)
		removal(t, a, ctx, engine, "1")
		if name != "no image" && (len(engine.probed) == 0 || len(engine.probed[0].Mounts) != 1) {
			t.Error(name, "the storage was not looked at")
		}
		if name == "storage not mounted" && !strings.Contains(itemOf(a, "a").Detail, "has no .dill-storage") {
			t.Error(itemOf(a, "a").Detail)
		}
		r := itemOf(a, "a")
		if got := states(t, a)["a"]; got != test.record || r.State != test.state || r.Stopped != test.stopped || r.Verb != VerbRemove {
			t.Errorf("%s: %s %+v", name, got, r)
		}
		if test.was == "" && test.state != ResourceDone && (len(engine.ran) > 1 || states(t, a)["b"] != SnapshotExpired || itemOf(a, "b").State != ResourceKept) {
			t.Error(name, "went on:", engine.ran, states(t, a))
		}
	}
}

// A cancel ends the command that runs, and no other is started.
func TestRemoveSnapshotsCancelled(t *testing.T) {
	t.Parallel()
	a, ctx, engine := removingRun(t, snap("a", 1, SnapshotExpired), snap("b", 2, SnapshotExpired), snap("c", 3, SnapshotSaved))
	ctx, cancel := context.WithCancel(ctx)
	engine.onStart = func(string) { cancel() }
	removal(t, a, ctx, engine, "1")
	if states(t, a)["a"] != SnapshotRemoveFailed || states(t, a)["b"] != SnapshotExpired || len(engine.ran) != 1 {
		t.Fatal(states(t, a), engine.ran)
	}
	if r := itemOf(a, "a"); !strings.Contains(r.Detail, "cancelled") || !r.Stopped {
		t.Fatalf("%+v", r)
	}
}

// closableEngine is a removingEngine that a run opens and closes.
type closableEngine struct{ *removingEngine }

func (closableEngine) Close() error { return nil }

// Only a deployment that succeeded removes what the plan listed: not one that
// failed, nor one that put the previous containers back.
func TestRemoveSnapshotsOnlyAfterSuccess(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		err  error
		want SnapshotState
	}{
		"succeeded":   {nil, SnapshotRemoved},
		"failed":      {errors.New("failed"), SnapshotExpired},
		"rolled back": {&core.RolledBackError{Services: []string{"db"}, Err: errors.New("failed")}, SnapshotExpired},
	} {
		t.Run(name, func(t *testing.T) {
			a, ctx, engine := removingRun(t, snap("a", 1, SnapshotExpired), snap("b", 2, SnapshotSaved))
			a.h.engines = func(context.Context) (orchestrator.Engine, error) { return closableEngine{engine}, nil }
			pending, _, err := a.h.state.Admit(ctx, a.req.RequestID, "fingerprint", "DAEMON", "app", string(Up))
			if err != nil || pending == nil {
				t.Fatal(err)
			}
			defer pending.Close()
			if err := pending.Lock(ctx); err != nil {
				t.Fatal(err)
			}
			if err := pending.Start(); err != nil {
				t.Fatal(err)
			}
			a.removals, a.pending, a.started = planned(t, a, ctx, engine), pending, true
			if len(a.removals) != 1 || !slices.Equal(ids(a.removals[0]), []string{"a"}) {
				t.Fatalf("%+v", a.removals)
			}
			a.tidyKept(ctx, test.err)
			if got := states(t, a); got["a"] != test.want || got["b"] != SnapshotSaved || (len(engine.ran) == 1) != (test.err == nil) {
				t.Fatal(got, engine.ran)
			}
		})
	}
}

// What a killed request leaves, and the retry after it.
func TestRemoveSnapshotKilled(t *testing.T) {
	t.Parallel()
	killed := strings.Repeat("7", 32)
	labels := map[string]string{orchestrator.JobStackLabel: "app", orchestrator.JobNameLabel: "snapshot:db",
		orchestrator.SnapshotOperationLabel: "remove", orchestrator.SnapshotRequestLabel: killed}
	for name, test := range map[string]struct {
		state     SnapshotState
		container *orchestrator.JobState
		retry     bool
	}{
		"before the record":        {state: SnapshotExpired, container: &orchestrator.JobState{ID: "helper", Created: true}},
		"before the command":       {state: SnapshotRemoving, container: &orchestrator.JobState{ID: "helper", Created: true}, retry: true},
		"after it ended":           {state: SnapshotRemoving, container: &orchestrator.JobState{ID: "helper", Exited: true}, retry: true},
		"before the record of end": {state: SnapshotRemoving, retry: true},
	} {
		first := snap("a", 1, test.state)
		first.RemoveRequestID = killed
		a, ctx, engine := removingRun(t, first, snap("b", 2, SnapshotSaved))
		if test.container != nil {
			test.container.Labels = labels
			engine.container = test.container
		}
		got := removal(t, a, ctx, engine, "1")
		if !slices.Equal(ids(got[0]), []string{"a"}) || got[0].Snapshots[0].Retry != test.retry ||
			states(t, a)["a"] != SnapshotRemoved || !slices.Equal(engine.ran, []string{"a"}) {
			t.Errorf("%s: %+v %v %v", name, got, states(t, a), engine.ran)
		}
	}
}

// What an earlier request left running is told to stop, and the snapshot is
// removed only once its container is.
func TestRemoveSnapshotStillRunning(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		stuck, kept bool
		record      SnapshotState
		ran         int
	}{
		"stops":             {record: SnapshotRemoved, ran: 1},
		"does not stop":     {stuck: true, record: SnapshotRemoving},
		"cannot be removed": {kept: true, record: SnapshotRemoving},
	} {
		first := snap("a", 1, SnapshotRemoving)
		first.RemoveRequestID = strings.Repeat("7", 32)
		a, ctx, engine := removingRun(t, first, snap("b", 2, SnapshotSaved))
		engine.stuck = test.stuck
		if test.kept {
			engine.removeErr = errors.New("no")
		}
		engine.container = &orchestrator.JobState{ID: "helper", Running: true, Labels: map[string]string{orchestrator.JobStackLabel: "app",
			orchestrator.JobNameLabel: "snapshot:db", orchestrator.SnapshotOperationLabel: "remove"}}
		got := removal(t, a, ctx, engine, "1")
		if !slices.Equal(ids(got[0]), []string{"a"}) || states(t, a)["a"] != test.record || len(engine.ran) != test.ran {
			t.Error(name, got, states(t, a), engine.ran)
		}
	}
}

// The mounts and environment of a block say where it saves. One saved
// elsewhere, or with nothing noted, is not removed.
func TestRemoveSnapshotElsewhere(t *testing.T) {
	t.Parallel()
	text := func(s string) []json.RawMessage { return []json.RawMessage{json.RawMessage(s)} }
	const mounted = `{"type":"bind","source":"/backups","target":"/b"}`
	for name, change := range map[string]func(*config.Service){
		"source":      func(s *config.Service) { s.Snapshot.Mounts = text(`{"type":"bind","source":"/other","target":"/b"}`) },
		"target":      func(s *config.Service) { s.Snapshot.Mounts = text(`{"type":"bind","source":"/backups","target":"/c"}`) },
		"environment": func(s *config.Service) { s.Snapshot.Environment = map[string]string{"BUCKET": "other"} },
		"not noted":   nil,
	} {
		a, ctx, engine := removingRun(t)
		spec := a.ev.cfg.Services["db"]
		spec.Snapshot.Mounts, spec.Snapshot.Environment = text(mounted), map[string]string{"BUCKET": "one"}
		first, second := snap("a", 1, SnapshotExpired), snap("b", 2, SnapshotSaved)
		if change == nil {
			first.Place = ""
		}
		writeRecords(t, a, first, second)
		if change != nil {
			change(spec)
		}
		got := removal(t, a, ctx, engine, "1")
		if len(got) != 1 || got[0].Snapshots != nil || got[0].Why != whyElsewhere || len(engine.ran) != 0 || states(t, a)["a"] != SnapshotExpired {
			t.Error(name, got, engine.ran)
		}
	}
	// A save notes its place.
	a, _, _ := removingRun(t)
	id, err := (&snapshotRecords{a: a}).Saving("db", "sha256:one")
	if err != nil {
		t.Fatal(err)
	}
	file, err := a.h.readSnapshots("DAEMON", "app")
	if err != nil || len(file.Records) != 1 || file.Records[0].ID != id || file.Records[0].Place == "" ||
		file.Records[0].Place != a.h.place(a.ev.cfg, "app", "db") {
		t.Fatal(file.Records, err)
	}
}

// Before a save or restore, a removal that core has seen to have ended is
// settled to failed, whatever it had done.
func TestRemovalStopped(t *testing.T) {
	t.Parallel()
	running := snap("b", 2, SnapshotRemoving)
	running.RemoveRequestID = strings.Repeat("a", 32) // this request's
	a, _, _ := removingRun(t, snap("a", 1, SnapshotRemoving), running, snap("c", 3, SnapshotExpired))
	if err := (&snapshotRecords{a: a}).RemovalStopped("db"); err != nil {
		t.Fatal(err)
	}
	if got := states(t, a); got["a"] != SnapshotRemoveFailed || got["b"] != SnapshotRemoving || got["c"] != SnapshotExpired {
		t.Fatal(got)
	}
}

// A host of v0.31.0 writes the file whole, without the fields it does not know,
// and keeps the states.
func TestRemovalRecordsRewrittenByAnOlderHost(t *testing.T) {
	t.Parallel()
	removing := snap("a", 1, SnapshotRemoving)
	removing.RemoveRequestID = strings.Repeat("7", 32)
	a, ctx, engine := removingRun(t, removing, snap("b", 2, SnapshotRemoved), snap("c", 3, SnapshotRemoveFailed), snap("d", 4, SnapshotSaved))
	data, err := a.h.state.ReadSnapshots("DAEMON", "app")
	if err != nil {
		t.Fatal(err)
	}
	var old struct {
		Records []struct {
			ID        string    `json:"id"`
			Service   string    `json:"service"`
			State     string    `json:"state"`
			Created   time.Time `json:"created"`
			RequestID string    `json:"requestId"`
			ImageID   string    `json:"imageId"`
			Kind      string    `json:"kind,omitempty"`
		} `json:"records"`
	}
	if err := json.Unmarshal(data, &old); err != nil {
		t.Fatal(err)
	}
	if data, err = json.Marshal(old); err != nil {
		t.Fatal(err)
	}
	if err := a.h.state.WriteSnapshots("DAEMON", "app", data); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"a": "may be incomplete", "b": "was removed", "c": "may be incomplete"} {
		file, err := a.h.readSnapshots("DAEMON", "app")
		if err != nil {
			t.Fatal(err)
		}
		err = restorable(a.ev.cfg, Request{Restore: map[string]string{"db": id}, Images: map[string]string{"db": "sha256:" + id}}, file)
		var refused *Error
		if !errors.As(err, &refused) || !strings.Contains(refused.Detail, want) {
			t.Error(id, err)
		}
	}
	// Without the note of where they were saved, none is removed.
	got := removal(t, a, ctx, engine, "1")
	if got[0].Snapshots != nil || got[0].Why != whyElsewhere || len(engine.ran) != 0 || states(t, a)["b"] != SnapshotRemoved {
		t.Fatalf("%+v %v", got, states(t, a))
	}
}

func TestCheckRemoveSnapshots(t *testing.T) {
	t.Parallel()
	for name, r := range map[string]Request{
		"not up":  {Action: Down, RemoveSnapshots: true},
		"restore": {Action: Up, RemoveSnapshots: true, Restore: map[string]string{"db": "a"}, Images: map[string]string{"db": "sha256:a"}},
		"accept":  {Action: Up, RemoveSnapshots: true, AcceptData: []string{"db"}},
	} {
		if err := checkPins(r); err == nil || !strings.Contains(err.Error()+fmt.Sprint(err.(*Error).Detail), "RemoveSnapshots") {
			t.Error(name, err)
		}
	}
	if err := checkPins(Request{Action: Up, RemoveSnapshots: true}); err != nil {
		t.Error(err)
	}
}

// What an earlier removal's container left is removed again, whatever its exit
// code: one that was told to stop can exit 0 having removed part.
func TestRemoveSnapshotLeftContainer(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		exit int
		ran  int
	}{"exited 0": {ran: 1}, "failed": {exit: 3, ran: 1}} {
		first := snap("a", 1, SnapshotRemoving)
		first.RemoveRequestID = strings.Repeat("7", 32)
		a, ctx, engine := removingRun(t, first, snap("b", 2, SnapshotSaved))
		engine.container = &orchestrator.JobState{ID: "helper", Exited: true, ExitCode: test.exit, Labels: map[string]string{
			orchestrator.JobStackLabel: "app", orchestrator.JobNameLabel: "snapshot:db",
			orchestrator.SnapshotOperationLabel: "remove", orchestrator.SnapshotIDLabel: "a"}}
		removal(t, a, ctx, engine, "1")
		if r := itemOf(a, "a"); r.State != ResourceDone || states(t, a)["a"] != SnapshotRemoved || len(engine.ran) != test.ran {
			t.Error(name, r, states(t, a), engine.ran)
		}
	}
}
