//go:build linux || darwin

package host

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
)

// restoring is a request that meets the note and mark of a restore that another
// request began.
func restoring(t *testing.T, runner SnapshotRunner, command string) (*applyRun, context.Context, *markEngine) {
	a, ctx := leftoverRun(t, runner)
	if command == "" {
		a.ev.cfg.Services["db"].Snapshot = &config.Snapshot{Image: "tool", Restore: []string{"load"}}
	}
	earlier := &applyRun{h: a.h, stack: a.stack, engineID: a.engineID, out: newEmitter("earlier", nil), byKey: map[string]*item{}, ev: a.ev}
	earlier.req = ApplyRequest{RequestID: strings.Repeat("b", 32), Request: Request{Restore: map[string]string{"db": "snap"}}}
	records := &snapshotRecords{a: earlier}
	id, err := records.Restoring("db", "snap", "sha256:new")
	if err != nil {
		t.Fatal(err)
	}
	if err := records.Marked("db"); err != nil {
		t.Fatal(err)
	}
	return a, ctx, &markEngine{marker: map[string]string{orchestrator.JobStackLabel: "app", orchestrator.JobNameLabel: "snapshot:db",
		orchestrator.SnapshotOperationLabel: "restore", orchestrator.SnapshotRunLabel: id,
		orchestrator.SnapshotRequestLabel: strings.Repeat("b", 32), orchestrator.SnapshotHostLabel: command}}
}

// Accepting never gets past a run that may still be going, and nothing but a
// restore or an acceptance gets past unknown data.
func TestClearRestore(t *testing.T) {
	accept := clearing{accepting: map[string]bool{"db": true}}
	again := clearing{restoring: map[string]bool{"db": true}}
	for name, test := range map[string]struct {
		runner       scripted
		container    bool // the run is a container that is still going
		acknowledged bool
		c            clearing
		passes       bool
		// gone says the mark is removed.
		gone, byWord bool
	}{
		"nothing asked":                  {runner: scripted{before: HostFailed}},
		"a save does not take over":      {runner: scripted{before: HostFailed}, c: clearing{saving: map[string]bool{"db": true}}},
		"accept, ended":                  {runner: scripted{before: HostFailed}, c: accept, passes: true, gone: true},
		"accept, succeeded after a kill": {runner: scripted{before: HostSucceeded}, c: accept, passes: true, gone: true},
		"restore again, ended":           {runner: scripted{before: HostFailed}, c: again, passes: true},
		"accept, running":                {runner: scripted{before: HostRunning}, c: accept},
		"accept, unknown":                {runner: scripted{before: HostUnknown}, c: accept},
		"restore again, unknown":         {runner: scripted{before: HostUnknown}, c: again},
		"accept, acked, still running":   {runner: scripted{before: HostRunning, after: HostRunning}, acknowledged: true, c: accept},
		"accept, acked, stops":           {runner: scripted{before: HostRunning, after: HostStopped}, acknowledged: true, c: accept, passes: true, gone: true},
		"accept, acked, unknown":         {runner: scripted{after: HostUnknown}, acknowledged: true, c: accept, passes: true, gone: true, byWord: true},
		"restore again, acked, unknown":  {runner: scripted{after: HostUnknown}, acknowledged: true, c: again},
		"restore again, acked, stops":    {runner: scripted{before: HostRunning, after: HostStopped}, acknowledged: true, c: again, passes: true},
		"acked, nothing asked":           {runner: scripted{before: HostStopped}, acknowledged: true},
		"container, accept":              {container: true, c: accept},
		"container, acked, accept":       {container: true, acknowledged: true, c: accept, passes: true, gone: true},
	} {
		t.Run(name, func(t *testing.T) {
			// A run that goes on is one StopHostRun gives up on after its limit.
			if test.runner.after == HostRunning {
				real := stopHostRun
				stopHostRun = func(context.Context, SnapshotRunner, string) (HostRunState, bool) { return HostRunning, false }
				t.Cleanup(func() { stopHostRun = real })
			}
			command := "zfs"
			if test.container {
				command = ""
			}
			a, ctx, engine := restoring(t, &test.runner, command)
			if test.container {
				engine.container = &orchestrator.JobState{ID: "helper", Running: true,
					Labels: map[string]string{orchestrator.JobStackLabel: "app", orchestrator.JobNameLabel: "snapshot:db"}}
			}
			l, err := a.h.one(ctx, engine)
			if err != nil || l == nil || !l.restore || !l.blocks() {
				t.Fatal(l, err)
			}
			if l.safety != "" {
				t.Error(l.safety)
			}
			l.acknowledged = test.acknowledged
			err = a.clearRestore(ctx, engine, l, test.c)
			if (err == nil) != test.passes || (engine.marker == nil) != test.gone {
				t.Fatal(err, engine.marker)
			}
			if (strings.Contains(a.notes["db"], "operator's word")) != test.byWord {
				t.Error(a.notes)
			}
			file, err := a.h.readSnapshots("DAEMON", "app")
			if err != nil || (file.Restores["db"] == nil) != test.gone {
				t.Error(file.Restores, err)
			}
		})
	}
}

// A marker someone removed is made up for by the note.
func TestRestoreNoteWithoutMark(t *testing.T) {
	a, ctx, _ := restoring(t, &scripted{before: HostFailed}, "zfs")
	engine := &markEngine{}
	l, err := a.h.one(ctx, engine)
	if err != nil || l == nil || !l.restore || l.marker {
		t.Fatal(l, err)
	}
	if err := a.clearLeftovers(ctx, engine, []string{"db"}, clearing{}); err == nil {
		t.Fatal("started on unknown data")
	} else if failure := (*Error)(nil); !errors.As(err, &failure) || failure.Reason != ReasonDataUnknown {
		t.Fatal(err)
	}
}

// A request that ended between its note and its mark touched nothing.
func TestRestoreNoteBeforeMark(t *testing.T) {
	a, ctx := leftoverRun(t, &scripted{before: HostSucceeded})
	records := &snapshotRecords{a: a}
	if _, err := records.Restoring("db", "snap", ""); err != nil {
		t.Fatal(err)
	}
	if l, err := a.h.one(ctx, &markEngine{}); err != nil || l != nil && l.restore {
		t.Fatal(l, err)
	}
	if unknown, err := records.Unknown("db"); err != nil || unknown {
		t.Fatal(unknown, err)
	}
}

// The service's container is found by its labels, whatever it is named, so a
// restore is never run again over what it has written.
func TestRestoredContainerByLabels(t *testing.T) {
	for name, c := range map[string]clearing{
		"retry":  {restoring: map[string]bool{"db": true}},
		"accept": {accepting: map[string]bool{"db": true}},
	} {
		a, ctx, engine := restoring(t, &scripted{}, "zfs")
		if err := (&snapshotRecords{a: a}).Restored("db"); err != nil {
			t.Fatal(err)
		}
		engine.service = "my-database"
		l, err := a.h.one(ctx, engine)
		if err != nil || !l.exists {
			t.Fatal(name, l, err)
		}
		err = a.clearRestore(ctx, engine, l, c)
		if (err == nil) != (name == "accept") {
			t.Fatal(name, err)
		}
		engine.listErr = errors.New("no answer")
		// Once accepted there is nothing to look up.
		if _, err := a.h.one(ctx, engine); err == nil && name == "retry" {
			t.Fatal(name, "a lookup that failed was taken for none")
		}
	}
}

// With the mark and no note, a service's container may have written since a
// restore that succeeded: only accepting goes on. Without one, a retry may.
func TestRestoreMarkOnly(t *testing.T) {
	for name, test := range map[string]struct {
		container string
		c         clearing
		passes    bool
	}{
		"retry, container":    {"app_db", clearing{restoring: map[string]bool{"db": true}}, false},
		"accept, container":   {"app_db", clearing{accepting: map[string]bool{"db": true}}, true},
		"retry, no container": {"", clearing{restoring: map[string]bool{"db": true}}, true},
	} {
		a, ctx, engine := restoring(t, &scripted{before: HostFailed}, "zfs")
		if err := (&snapshotRecords{a: a}).Created("db"); err != nil { // the note is lost
			t.Fatal(err)
		}
		engine.service = test.container
		l, err := a.h.one(ctx, engine)
		if err != nil || l == nil || !l.restore || l.recorded {
			t.Fatal(name, l, err)
		}
		want := DataUnknown{Service: "db", RequestID: strings.Repeat("b", 32), ServiceCreated: test.container != ""}
		if got := dataUnknown(map[string]*leftover{"db": l}); len(got) != 1 || got[0] != want {
			t.Error(name, got)
		}
		status, _, _ := unknownCheck(Request{Restore: map[string]string{"db": "snap"}}, l)
		if (status == CheckFail) != (test.container != "") {
			t.Error(name, status)
		}
		if err := a.clearRestore(ctx, engine, l, test.c); (err == nil) != test.passes {
			t.Error(name, err)
		}
	}
}

// A retry keeps the safety snapshot of the first attempt, which does not expire.
func TestRestoreSafetyKept(t *testing.T) {
	a, ctx := leftoverRun(t, &scripted{before: HostFailed})
	attempt := func(request string) (*snapshotRecords, string) {
		next := &applyRun{h: a.h, stack: a.stack, engineID: a.engineID, out: newEmitter(request, nil), byKey: map[string]*item{}, ev: a.ev,
			req: ApplyRequest{RequestID: strings.Repeat(request, 32), Request: Request{Restore: map[string]string{"db": "snap"}}}}
		records := &snapshotRecords{a: next}
		id := ""
		if request == "c" {
			var err error
			if id, err = records.Saving("db", ""); err != nil {
				t.Fatal(err)
			}
			if err := records.Saved("db", id, "saved", "", true); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := records.Restoring("db", "snap", ""); err != nil {
			t.Fatal(err)
		}
		if err := records.Marked("db"); err != nil {
			t.Fatal(err)
		}
		return records, id
	}
	_, safety := attempt("c")
	attempt("d")
	l, err := a.h.one(ctx, &markEngine{})
	if err != nil || l.safety != safety || l.requestID != strings.Repeat("d", 32) {
		t.Fatal(l, err)
	}
	file, err := a.h.readSnapshots("DAEMON", "app")
	if err != nil || !slices.Contains(held(Request{}, file.Restores), safety) {
		t.Fatal(file.Restores, err)
	}
}

// What a request is told of unknown data, by how far the restore got.
func TestUnknownData(t *testing.T) {
	base := leftover{service: "db", restore: true, stopped: true, snapshotID: "snap", runID: "run"}
	base.recorded = true
	done, created := base, base
	done.restored = true
	created.restored, created.exists = true, true
	unrecorded := base
	unrecorded.recorded, unrecorded.snapshotID, unrecorded.exists = false, "", true
	running := base
	running.stopped = false
	acked := running
	acked.acknowledged = true
	answered := acked
	answered.state = HostRunning
	restore := Request{Restore: map[string]string{"db": "snap"}}
	accept := Request{AcceptData: []string{"db"}}
	for name, test := range map[string]struct {
		left    leftover
		request Request
		status  CheckStatus
		says    string
	}{
		"nothing asked":             {base, Request{}, CheckFail, "is unknown after a restore of snap"},
		"restore again":             {base, restore, "", ""},
		"accept":                    {base, accept, CheckUnknown, "is accepted as it is"},
		"may run, restore":          {running, restore, CheckFail, "may still be running"},
		"may run, accept":           {running, accept, CheckFail, "may still be running"},
		"acked unknown, restore":    {acked, restore, CheckFail, "cannot be proven to have stopped"},
		"acked unknown, accept":     {acked, accept, CheckUnknown, "told to stop"},
		"acked running, restore":    {answered, restore, CheckUnknown, "told to stop first"},
		"mark only, restore":        {unrecorded, restore, CheckFail, "no record"},
		"mark only, nothing asked":  {unrecorded, Request{}, CheckFail, "no record"},
		"mark only, accept":         {unrecorded, accept, CheckUnknown, "is accepted"},
		"restored, nothing created": {done, Request{}, CheckFail, "nothing has written since"},
		"restored, restore again":   {done, restore, "", ""},
		"restored and created":      {created, Request{}, CheckFail, "may have written since"},
		"created, restore again":    {created, restore, CheckFail, "would discard those writes"},
		"created, accept":           {created, accept, CheckUnknown, "is accepted"},
	} {
		status, text, _ := unknownCheck(test.request, &test.left)
		if status != test.status || !strings.Contains(text, test.says) {
			t.Error(name, status, text)
		}
	}
	if err := created.refusal("app"); !errors.Is(err, orchestrator.ErrDataUnknown) || !strings.Contains(err.Error(), "may have written") {
		t.Error(err)
	}
}

// A plan names the snapshot, its time and image, and the safety save as a step
// of its own.
func TestRestoreSteps(t *testing.T) {
	created := time.Unix(100, 0)
	cfg := &config.DillConfig{Services: map[string]*config.Service{"db": {Image: "a", Snapshot: &config.Snapshot{Host: "zfs"}}}}
	computed := &plan.Plan{Changes: []plan.Change{{Service: "db", Kind: plan.KindCreate}}}
	request := Request{Action: Up, Restore: map[string]string{"db": "snap"}}
	found := observed{records: map[string]SnapshotRecord{"snap": {ID: "snap", Created: created, ImageID: "image"}}}
	for name, test := range map[string]struct {
		left    *leftover
		skip    []string
		action  SnapshotAction
		why     string
		unknown []DataUnknown
	}{
		"saved first": {action: SnapshotSave},
		"skipped":     {skip: []string{"db"}, action: SnapshotSkip, why: skippedByRequest},
		"marked": {left: &leftover{service: "db", restore: true, stopped: true, snapshotID: "other", requestID: "r"},
			action: SnapshotSkip, why: unknownData, unknown: []DataUnknown{{Service: "db", SnapshotID: "other", RequestID: "r"}}},
	} {
		request.SkipSnapshots = test.skip
		found.left = map[string]*leftover{}
		if test.left != nil {
			found.left["db"] = test.left
		}
		steps := snapshotSteps(cfg, request, computed, found)
		if len(steps) != 2 || steps[0].Kind != SnapshotSafety || steps[0].Action != test.action || steps[0].Detail != test.why {
			t.Fatal(name, steps)
		}
		if s := steps[1]; s.Action != SnapshotRestore || s.SnapshotID != "snap" || !s.Created.Equal(created) || s.ImageID != "image" {
			t.Error(name, s)
		}
		if got := dataUnknown(found.left); !slices.Equal(got, test.unknown) {
			t.Error(name, got)
		}
	}
}

// People are shown a check's Detail and Remedy as they are: neither names a
// field of the Go API.
func TestChecksSayNoGoNames(t *testing.T) {
	var checks []Check
	add := func(status CheckStatus, detail, remedy string) {
		checks = append(checks, Check{Status: status, Detail: detail, Remedy: remedy})
	}
	requests := []Request{{}, {Restore: map[string]string{"db": "snap"}}, {AcceptData: []string{"db"}}}
	// Every shape of unknown data.
	for bits := range 1 << 5 {
		for _, command := range []string{"", "zfs"} {
			for _, state := range []HostRunState{"", HostRunning, HostUnknown} {
				l := &leftover{service: "db", restore: true, command: command, state: state, snapshotID: "snap", runID: "run",
					stopped: bits&1 != 0, acknowledged: bits&2 != 0, recorded: bits&4 != 0, restored: bits&8 != 0, exists: bits&16 != 0}
				for _, request := range requests {
					add(unknownCheck(request, l))
				}
				add(CheckFail, l.refusal("app").Error(), "")
			}
		}
	}
	// Every other check of a snapshot.
	cfg := &config.DillConfig{Services: map[string]*config.Service{"db": {Image: "a", Snapshot: &config.Snapshot{Host: "zfs"}}}}
	computed := &plan.Plan{Changes: []plan.Change{{Service: "db", Kind: plan.KindRecreate}}}
	steps := []SnapshotStep{{Service: "db", Action: SnapshotSkip, Kind: SnapshotSafety, Detail: skippedByRequest},
		{Service: "db", Action: SnapshotRestore, SnapshotID: "snap", SharedWith: []string{"app_web"}},
		{Service: "db", Action: SnapshotSave, Host: "zfs", WhileRunning: true}}
	for _, answer := range []runnerAnswer{0, runnerRefused, runnerFailed} {
		for _, acknowledged := range []bool{false, true} {
			found := observed{stack: "app", allowed: map[string]runnerAnswer{}, anonymous: map[string]bool{"db": true},
				left: map[string]*leftover{"db": {service: "db", command: "zfs", acknowledged: acknowledged}}}
			if answer != 0 {
				found.allowed["db"] = answer
			}
			checks = append(checks, snapshotChecks(cfg, requests[0], steps, computed, found)...)
			checks = append(checks, snapshotChecks(cfg, requests[0], nil, computed, found)...)
		}
	}
	checks = append(checks, Check{Detail: unknownData}, Check{Detail: skippedByRequest})
	names := regexp.MustCompile(`SkipSnapshots|AcceptData|JobImages|\bImages\b|Request\.`)
	for _, c := range checks {
		if names.MatchString(c.Detail) || names.MatchString(c.Remedy) {
			t.Error(c.Detail, "|", c.Remedy)
		}
	}
}

// The note says the restore succeeded before the service is created, and goes
// only once it is.
func TestRestoreNote(t *testing.T) {
	a, _, _ := restoring(t, &scripted{}, "zfs")
	records := &snapshotRecords{a: a}
	note := func() *restoreNote {
		file, err := a.h.readSnapshots("DAEMON", "app")
		if err != nil {
			t.Fatal(err)
		}
		return file.Restores["db"]
	}
	if unknown, err := records.Unknown("db"); err != nil || !unknown || note().Restored || note().Stopped {
		t.Fatal(unknown, err, note())
	}
	records.Failed("db", "unknown", "", true)
	if note() == nil || !note().Stopped {
		t.Fatal(note())
	}
	if err := records.Abandoned("db", "", false); err != nil || note() == nil {
		t.Fatal(note(), err)
	}
	if err := records.Restored("db"); err != nil || !note().Restored {
		t.Fatal(note(), err)
	}
	if err := records.Created("db"); err != nil || note() != nil {
		t.Fatal(note(), err)
	}
	if file, err := a.h.readSnapshots("DAEMON", "app"); err != nil || file.Images["db"] != "sha256:new" {
		t.Fatal(file.Images, err)
	}
}

func TestCheckRestore(t *testing.T) {
	image := "sha256:" + strings.Repeat("a", 64)
	cfg := &config.DillConfig{Services: map[string]*config.Service{
		"db":    {Image: "a", Snapshot: &config.Snapshot{Image: "tool", Save: []string{"dump"}, Restore: []string{"load"}}},
		"keeps": {Image: "a", Snapshot: &config.Snapshot{Image: "tool", Save: []string{"dump"}}},
		"host":  {Image: "a", Snapshot: &config.Snapshot{Host: "zfs"}},
		"web":   {Image: "a"},
	}}
	ok := func(name string) Request {
		return Request{Action: Up, Restore: map[string]string{name: "snap"}, Images: map[string]string{name: image}}
	}
	for _, name := range []string{"db", "host"} {
		if err := checkRestore(cfg, ok(name)); err != nil {
			t.Error(name, err)
		}
	}
	for name, request := range map[string]Request{
		"no restore command": ok("keeps"),
		"no block":           ok("web"),
		"no service":         ok("cache"),
		"not selected":       {Action: Up, Services: []string{"web"}, Restore: map[string]string{"db": "snap"}, Images: map[string]string{"db": image}},
		"no image":           {Action: Up, Restore: map[string]string{"db": "snap"}},
		"both":               {Action: Up, Restore: map[string]string{"db": "snap"}, AcceptData: []string{"db"}, Images: map[string]string{"db": image}},
		"accepts nothing":    {Action: Up, AcceptData: []string{"cache"}},
	} {
		if checkRestore(cfg, request) == nil {
			t.Error(name)
		}
	}
	for name, request := range map[string]Request{
		"with start":     {Action: Start, Restore: map[string]string{"db": "snap"}},
		"with rollback":  {Action: Up, Rollback: true, Restore: map[string]string{"db": "snap"}, Images: map[string]string{"db": image}},
		"without deps":   {Action: Up, NoDeps: true, Restore: map[string]string{"db": "snap"}, Images: map[string]string{"db": image}},
		"accept on stop": {Action: Stop, AcceptData: []string{"db"}},
	} {
		if checkPins(request) == nil {
			t.Error(name)
		}
	}
	record := SnapshotRecord{ID: "snap", Service: "db", State: SnapshotSaved, ImageID: image}
	other := func(change func(*SnapshotRecord)) SnapshotRecord {
		r := record
		change(&r)
		return r
	}
	for name, test := range map[string]struct {
		record SnapshotRecord
		ok     bool
	}{
		"saved":           {record, true},
		"expired":         {other(func(r *SnapshotRecord) { r.State = SnapshotExpired }), true},
		"failed":          {other(func(r *SnapshotRecord) { r.State = SnapshotFailed }), false},
		"unknown":         {other(func(r *SnapshotRecord) { r.State = SnapshotUnknown }), false},
		"another service": {other(func(r *SnapshotRecord) { r.Service = "web" }), false},
		"another image":   {other(func(r *SnapshotRecord) { r.ImageID = "sha256:" + strings.Repeat("c", 64) }), false},
		"no image":        {other(func(r *SnapshotRecord) { r.ImageID = "" }), false},
		"a host's":        {other(func(r *SnapshotRecord) { r.Host = "zfs" }), false},
	} {
		err := restorable(cfg, ok("db"), snapshotFile{Records: []SnapshotRecord{test.record}})
		if (err == nil) != test.ok {
			t.Error(name, err)
		}
	}
}

// The safety saves are counted by themselves, and a snapshot being restored
// stays.
func TestExpiredDuringRestore(t *testing.T) {
	now := time.Now()
	record := func(id string, age time.Duration, kind SnapshotKind) SnapshotRecord {
		return SnapshotRecord{ID: id, Service: "db", State: SnapshotSaved, Kind: kind, Created: now.Add(-age)}
	}
	records := []SnapshotRecord{record("old", 4*time.Hour, ""), record("older-safety", 3*time.Hour, SnapshotSafety),
		record("newer", 2*time.Hour, SnapshotUpdate), record("safety", time.Hour, SnapshotSafety)}
	keep := config.SnapshotKeep{Count: 1}
	if got := expired(records, "db", keep, now); !slices.Equal(got, []string{"older-safety", "old"}) {
		t.Error(got)
	}
	records = []SnapshotRecord{record("old", 4*time.Hour, ""), record("newer", 2*time.Hour, "")}
	if got := expired(records, "db", keep, now, "old"); got != nil {
		t.Error(got)
	}
}
