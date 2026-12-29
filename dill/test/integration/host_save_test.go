//go:build integration

package integration

import (
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// A Save stops, saves and starts the service as it is, leaves a stopped one
// stopped, and what it saved can be restored.
func TestHostApplySave(t *testing.T) {
	f := snapshotFixture{applyFixture: newApplyFixture(t)}
	f.removeVolumes()
	succeed := func(r host.Request) host.Result {
		t.Helper()
		res, err := f.apply(r, f.plan(r))
		if err != nil || res.Outcome != host.OutcomeSucceeded {
			t.Fatal(err, failureDetail(err), res)
		}
		return res
	}
	// save is a Save of the recipe whose block is given.
	save := func(block string) host.Request {
		r := f.use(applyImage, block)
		return host.Request{Action: host.Save, Stack: r.Stack, Recipe: r.Recipe}
	}
	newest := func() host.SnapshotRecord {
		t.Helper()
		records := f.records()
		if len(records) == 0 {
			t.Fatal("nothing is recorded")
		}
		return records[0]
	}

	succeed(f.use(applyImage, restoreData))
	f.write("before")
	id, _ := f.container()

	r := save(restoreData)
	if p := f.plan(r); len(p.Snapshots) != 1 || p.Snapshots[0].Action != host.SnapshotSave || p.Snapshots[0].WhileRunning ||
		len(p.Changes) != 1 || p.Changes[0].Verb != host.VerbRestart {
		t.Fatalf("plan: %+v %+v", p.Snapshots, p.Changes)
	}
	res := succeed(r)
	if now, running := f.container(); now != id || !running {
		t.Fatal("the service was replaced or is not running", now, running)
	}
	proven(t, res, host.VerbSave, true, false)
	saved := newest()
	if saved.Kind != host.SnapshotScheduled || saved.State != host.SnapshotSaved || saved.ImageID == "" || f.saved(saved.ID) != "before" {
		t.Fatalf("record: %+v", saved)
	}

	// A save that fails leaves the service running.
	r = save(`save { "false" }`)
	res, err := f.apply(r, f.plan(r))
	if err == nil || res.Outcome != host.OutcomeFailed || res.Reason != host.ReasonSnapshotFailed {
		t.Fatal(err, failureDetail(err), res)
	}
	if now, running := f.container(); now != id || !running {
		t.Fatal("the service is not running", now, running)
	}
	proven(t, res, host.VerbSave, true, true)

	// One that was stopped is saved and stays stopped.
	runEngine(t, f.env, "stop", f.name())
	succeed(save(restoreData))
	if now, running := f.container(); now != id || running {
		t.Fatal("a stopped service was started or replaced", now, running)
	}
	if got := newest(); got.ID == saved.ID || f.saved(got.ID) != "before" {
		t.Fatalf("record: %+v", got)
	}
	if tags := f.snapshotTags(); !slices.ContainsFunc(tags, func(ref string) bool { return strings.HasSuffix(ref, newest().ID) }) {
		t.Fatal("the image of its data is not held", tags)
	}

	// A scheduled snapshot is restored like any other.
	runEngine(t, f.env, "start", f.name())
	f.write("after")
	restore := f.use(applyImage, restoreData)
	saved = newest()
	restore.Restore = map[string]string{"db": saved.ID}
	restore.Images = map[string]string{"db": saved.ImageID}
	// keep is 1 by each kind: the safety copy does not push out the scheduled one.
	succeed(restore)
	if got := runEngine(t, f.env, "exec", f.name(), "cat", "/data/f"); got != "before" {
		t.Fatal("restored", got)
	}
}
