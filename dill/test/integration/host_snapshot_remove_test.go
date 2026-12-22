//go:build integration

package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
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

// A request that changes no container still removes, and then nothing else looks
// at the storage of the copies: where it is not mounted, the command would find
// nothing and seem to have removed them.
func TestHostApplySnapshotRemovalUnmounted(t *testing.T) {
	f := snapshotFixture{applyFixture: newApplyFixture(t)}
	f.removeVolumes()
	runEngine(t, f.env, "pull", snapshotOtherImage)
	nas, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(nas, ".dill-storage")
	mark := func() {
		t.Helper()
		if err := os.WriteFile(marker, []byte("nas"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mark()
	block := strings.Replace(removeCopy, `new VolumeMount { volume = "backups"; target = "/backups" }`,
		`new BindMount { source = "`+nas+`"; target = "/backups"; expect = new StorageMarker { id = "nas" } }`, 1)
	if block == removeCopy {
		t.Fatal("the block's mount has changed")
	}
	up := func(r host.Request) host.Result {
		t.Helper()
		res, err := f.apply(r, f.plan(r))
		if err != nil || res.Outcome != host.OutcomeSucceeded {
			t.Fatal(err, failureDetail(err), res)
		}
		return res
	}
	up(f.use(applyImage, block))
	runEngine(t, f.env, "exec", f.stack+"_db", "sh", "-c", "echo live > /data/f")
	up(f.use(snapshotOtherImage, block))
	old := f.records()[0].ID
	up(f.use(applyImage, block))

	remove := func() host.ResourceResult {
		t.Helper()
		r := f.use(applyImage, block)
		r.RemoveSnapshots = true
		for _, item := range up(r).Resources {
			if item.Resource.Kind == host.Snapshot && item.Resource.Name == old && item.Verb == host.VerbRemove {
				return item
			}
		}
		t.Fatal("no removal of", old)
		return host.ResourceResult{}
	}
	state := func() host.SnapshotState {
		for _, r := range f.records() {
			if r.ID == old {
				return r.State
			}
		}
		return ""
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if item := remove(); item.State != host.ResourceKept || !strings.Contains(item.Detail, "has no .dill-storage") || state() != host.SnapshotExpired {
		t.Fatalf("%+v %s", item, state())
	}
	if _, err := os.Stat(filepath.Join(nas, old)); err != nil {
		t.Fatal("the copy:", err)
	}
	mark()
	if item := remove(); item.State != host.ResourceDone || state() != host.SnapshotRemoved {
		t.Fatalf("%+v %s", item, state())
	}
	if _, err := os.Stat(filepath.Join(nas, old)); !os.IsNotExist(err) {
		t.Fatal("the copy is still there:", err)
	}
	if left := f.helpers(); left != "" {
		t.Fatal("left behind:", left)
	}
}

// Podman leaves what is mounted below a read-only bind writable. Dill, on the
// engine's machine, sees such a mount and does not run the command.
func TestHostApplySnapshotRemovalNestedMount(t *testing.T) {
	f := snapshotFixture{applyFixture: newApplyFixture(t)}
	if f.env != "podman" || runtime.GOOS != "linux" || os.Geteuid() != 0 {
		t.Skip("needs root on Podman's own machine, to mount")
	}
	f.removeVolumes()
	runEngine(t, f.env, "pull", snapshotOtherImage)
	live := t.TempDir()
	below := filepath.Join(live, "sub")
	if err := os.Mkdir(below, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("mount", "-t", "tmpfs", "dill-test", below).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	unmount := func() { _ = exec.Command("umount", below).Run() }
	t.Cleanup(unmount)
	const data = `new VolumeMount { volume = "data"; target = "/data" }`
	bind := data + `; new BindMount { source = "` + live + `"; target = "/live" }`
	block := copyData + `; remove = List("sh", "-c", "if touch /live/top /live/sub/written 2>/dev/null || test -e /live/sub/written; then exit 9; fi; rm -f /backups/$DILL_SNAPSHOT_ID")`
	use := func(image string) host.Request {
		t.Helper()
		r := f.use(image, block)
		file := filepath.Join(f.root, "main.pkl")
		text, err := os.ReadFile(file)
		if err != nil || strings.Count(string(text), data) != 2 {
			t.Fatal(err, string(text))
		}
		if err := os.WriteFile(file, []byte(strings.ReplaceAll(string(text), data, bind)), 0o600); err != nil {
			t.Fatal(err)
		}
		return r
	}
	up := func(r host.Request) host.Result {
		t.Helper()
		res, err := f.apply(r, f.plan(r))
		if err != nil || res.Outcome != host.OutcomeSucceeded {
			t.Fatal(err, failureDetail(err), res)
		}
		return res
	}
	up(use(applyImage))
	runEngine(t, f.env, "exec", f.stack+"_db", "sh", "-c", "echo live > /data/f")
	up(use(snapshotOtherImage))
	old := f.records()[0].ID
	up(use(applyImage))
	remove := func() host.ResourceResult {
		t.Helper()
		r := use(applyImage)
		r.RemoveSnapshots = true
		for _, item := range up(r).Resources {
			if item.Resource.Kind == host.Snapshot && item.Resource.Name == old {
				return item
			}
		}
		t.Fatal("no removal of", old)
		return host.ResourceResult{}
	}
	if item := remove(); item.State != host.ResourceKept || !strings.Contains(item.Detail, "is mounted below a read-only mount") {
		t.Fatalf("%+v", item)
	}
	if left, err := os.ReadDir(below); err != nil || len(left) != 0 {
		t.Fatal("the command wrote below the bind:", left, err)
	}
	unmount()
	if item := remove(); item.State != host.ResourceDone {
		t.Fatalf("%+v", item)
	}
}
