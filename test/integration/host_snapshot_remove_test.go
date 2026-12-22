//go:build integration

package integration

import (
	"slices"
	"strings"
	"testing"

	"github.com/umayr/dill/host"
)

// removeCopy saves the file the service holds into the backups volume, and
// deletes a copy. The removal exits 9 if it can write the service's volume.
const removeCopy = copyData + `; remove = List("sh", "-c", "if touch /data/written 2>/dev/null; then exit 9; fi; rm -f /backups/$DILL_SNAPSHOT_ID")`

// Expired copies are deleted only when a request asks, exactly those the plan
// listed, by a command that cannot write the service's volume.
func TestHostApplySnapshotRemoval(t *testing.T) {
	f := snapshotFixture{applyFixture: newApplyFixture(t)}
	f.removeVolumes()
	runEngine(t, f.env, "pull", snapshotOtherImage)
	succeed := func(r host.Request) host.Result {
		t.Helper()
		res, err := f.apply(r, f.plan(r))
		if err != nil || res.Outcome != host.OutcomeSucceeded {
			t.Fatal(err, failureDetail(err), res)
		}
		return res
	}
	backups := func() []string {
		t.Helper()
		out := strings.Fields(runEngine(t, f.env, "run", "--rm", "-v", f.stack+"_backups:/backups", applyImage, "ls", "/backups"))
		slices.Sort(out)
		return out
	}

	succeed(f.use(applyImage, removeCopy))
	runEngine(t, f.env, "exec", f.stack+"_db", "sh", "-c", "echo live > /data/f")
	runEngine(t, f.env, "run", "--rm", "-v", f.stack+"_backups:/backups", applyImage, "touch", "/backups/not-dills")
	succeed(f.use(snapshotOtherImage, removeCopy))
	first := f.records()[0].ID
	succeed(f.use(applyImage, removeCopy))
	second := f.records()[0].ID

	// Without the request's word the expired copy stays.
	r := f.use(snapshotOtherImage, removeCopy)
	if p := f.plan(r); len(p.Removals) != 1 || p.Removals[0].Snapshots != nil || p.Removals[0].Waiting != 2 {
		t.Fatalf("%+v", p.Removals)
	}
	want := []string{first, second, "not-dills"}
	slices.Sort(want)
	if got := backups(); !slices.Equal(got, want) {
		t.Fatal(got, want)
	}

	r.RemoveSnapshots = true
	p := f.plan(r)
	var listed []string
	if len(p.Removals) == 1 {
		for _, s := range p.Removals[0].Snapshots {
			listed = append(listed, s.ID)
		}
	}
	if !slices.Equal(listed, []string{first, second}) {
		t.Fatalf("%+v", p.Removals)
	}
	res, err := f.apply(r, p)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, failureDetail(err), res)
	}
	removed := 0
	for _, item := range res.Resources {
		if item.Resource.Kind == host.Snapshot && item.Verb == host.VerbRemove {
			if item.State != host.ResourceDone || !item.Stopped || !slices.Contains(listed, item.Resource.Name) {
				t.Fatalf("%+v", item)
			}
			removed++
		}
	}
	records := f.records()
	third := records[0].ID
	if removed != 2 || records[0].State != host.SnapshotSaved {
		t.Fatal(removed, records, res.Resources)
	}
	for _, record := range records[1:] {
		if record.State != host.SnapshotRemoved {
			t.Fatal(records)
		}
	}
	want = []string{third, "not-dills"}
	slices.Sort(want)
	if got := backups(); !slices.Equal(got, want) || f.saved(third) != "live" {
		t.Fatal(got, want)
	}
	if got := runEngine(t, f.env, "exec", f.stack+"_db", "sh", "-c", "cat /data/f; ls /data"); got != "live\nf" {
		t.Fatalf("the service's volume: %q", got)
	}
	if left := f.helpers(); left != "" {
		t.Fatal("left behind:", left)
	}
}
