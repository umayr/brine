//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

const restoreData = copyData + `; restore = List("sh", "-c", "cp /backups/$DILL_SNAPSHOT_ID /data/f")`

func (f snapshotFixture) write(value string) {
	f.t.Helper()
	runEngine(f.t, f.env, "exec", f.name(), "sh", "-c", "echo "+value+" > /data/f")
}

// data reads the volume, whether or not the service is there.
func (f snapshotFixture) data() string {
	f.t.Helper()
	return runEngine(f.t, f.env, "run", "--rm", "-v", f.stack+"_data:/data", applyImage, "cat", "/data/f")
}

func (f snapshotFixture) restore(record host.SnapshotRecord, snapshot string) host.Request {
	r := f.use(applyImage, snapshot)
	r.Restore = map[string]string{"db": record.ID}
	r.Images = map[string]string{"db": record.ImageID}
	return r
}

func (f snapshotFixture) succeed(r host.Request) {
	f.t.Helper()
	if res, err := f.apply(r, f.plan(r)); err != nil || res.Outcome != host.OutcomeSucceeded {
		f.t.Fatal(err, failureDetail(err), res)
	}
}

func (f snapshotFixture) marks() string {
	f.t.Helper()
	return runEngine(f.t, f.env, "volume", "ls", "-q", "--filter", "label=dill.job-stack="+f.stack)
}

func (f snapshotFixture) removeMarks() {
	f.t.Cleanup(func() {
		if name, err := runEngineRaw(f.t, f.env, "volume", "ls", "-q", "--filter", "label=dill.job-stack="+f.stack); err == nil && strings.TrimSpace(name) != "" {
			_, _ = runEngineRaw(f.t, f.env, "volume", "rm", strings.TrimSpace(name))
		}
	})
}

// updated is a service that holds "new" on a later image, with a snapshot of
// when it held "old".
func updated(t *testing.T, f snapshotFixture) host.SnapshotRecord {
	t.Helper()
	runEngine(t, f.env, "pull", snapshotOtherImage)
	f.succeed(f.use(applyImage, restoreData))
	f.write("old")
	f.succeed(f.use(snapshotOtherImage, restoreData))
	f.write("new")
	records := f.records()
	if len(records) != 1 || records[0].State != host.SnapshotSaved {
		t.Fatal(records)
	}
	return records[0]
}

// dataUnknown is what every way of starting the service says of a marked one.
func (f snapshotFixture) dataUnknown() {
	f.t.Helper()
	if f.marks() == "" {
		f.t.Fatal("no mark")
	}
	cli := exec.Command(f.bin, "--engine", f.env, "-f", filepath.Join(f.root, "main.pkl"), "-p", f.stack, "start")
	cli.Env = append(os.Environ(), "VALUE=x")
	if out, err := cli.CombinedOutput(); err == nil {
		f.t.Fatal("dill start on unknown data:", string(out))
	}
	up := f.use(applyImage, restoreData)
	p := f.plan(up)
	if len(p.DataUnknown) != 1 || p.DataUnknown[0].Service != "db" || p.DataUnknown[0].SnapshotID == "" || p.DataUnknown[0].RequestID == "" {
		f.t.Fatal(p.DataUnknown)
	}
	if !slices.ContainsFunc(p.Checks, func(c host.Check) bool { return c.ID == host.CheckSnapshot && c.Status == host.CheckFail }) {
		f.t.Fatal(p.Checks)
	}
	if _, err := f.apply(up, p); reasonOf(f.t, err) != host.ReasonDataUnknown {
		f.t.Fatal(err, failureDetail(err))
	}
	if ids := runEngine(f.t, f.env, "ps", "-q", "--filter", "label=dill.stack="+f.stack); ids != "" {
		f.t.Fatal("running on unknown data:", ids)
	}
}

// A restore puts the old data back on the image it ran with, and the snapshot
// it takes first brings the new data back.
func TestHostApplyRestore(t *testing.T) {
	f := snapshotFixture{applyFixture: newApplyFixture(t)}
	f.removeVolumes()
	f.removeMarks()
	first := updated(t, f)

	steps := f.plan(f.restore(first, restoreData)).Snapshots
	if len(steps) != 2 || steps[0].Kind != host.SnapshotSafety || steps[0].Action != host.SnapshotSave || steps[1].Action != host.SnapshotRestore ||
		steps[1].SnapshotID != first.ID || steps[1].ImageID != first.ImageID || !steps[1].Created.Equal(first.Created) {
		t.Fatal(steps)
	}
	f.succeed(f.restore(first, restoreData))
	if got := f.data(); got != "old" {
		t.Fatal("restored", got)
	}
	if _, running := f.container(); !running || f.marks() != "" || f.helpers() != "" {
		t.Fatal(running, f.marks(), f.helpers())
	}
	records := f.records()
	i := slices.IndexFunc(records, func(s host.SnapshotRecord) bool { return s.Kind == host.SnapshotSafety })
	if i < 0 || records[i].State != host.SnapshotSaved || f.saved(records[i].ID) != "new" || records[i].ImageID == first.ImageID {
		t.Fatal(records)
	}
	safety := records[i]

	f.succeed(f.restore(safety, restoreData))
	if got := f.data(); got != "new" {
		t.Fatal("restored", got)
	}

	// A safety save that fails changes nothing and leaves the service running.
	before, _ := f.container()
	failing := strings.Replace(restoreData, `"cp /data/f /backups/$DILL_SNAPSHOT_ID"`, `"exit 3"`, 1)
	r := f.restore(first, failing)
	res, err := f.apply(r, f.plan(r))
	if err == nil || res.Outcome != host.OutcomeFailed || res.Reason != host.ReasonSnapshotFailed {
		t.Fatal(err, failureDetail(err), res)
	}
	if after, running := f.container(); after != before || !running || f.data() != "new" || f.marks() != "" {
		t.Fatal(before, after, running, f.data(), f.marks())
	}
	proven(t, res, host.VerbSave, true, true)
}

// A restore command that fails leaves the data unknown until a restore succeeds
// or the data is accepted.
func TestHostApplyRestoreFails(t *testing.T) {
	for _, settle := range []string{"restore", "accept"} {
		t.Run(settle, func(t *testing.T) {
			f := snapshotFixture{applyFixture: newApplyFixture(t)}
			f.removeVolumes()
			f.removeMarks()
			first := updated(t, f)
			broken := copyData + `; restore = List("sh", "-c", "echo half > /data/f; exit 3")`
			r := f.restore(first, broken)
			res, err := f.apply(r, f.plan(r))
			if err == nil || res.Outcome != host.OutcomeFailed || res.Reason != host.ReasonSnapshotFailed {
				t.Fatal(err, failureDetail(err), res)
			}
			// Its command ended, and the service stays down on purpose.
			proven(t, res, host.VerbRestore, true, false)
			proven(t, res, host.VerbSave, true, false)
			f.dataUnknown()
			if settle == "restore" {
				f.succeed(f.restore(first, restoreData))
				if got := f.data(); got != "old" || f.marks() != "" {
					t.Fatal(got, f.marks())
				}
				return
			}
			up := f.use(applyImage, restoreData)
			up.AcceptData = []string{"db"}
			f.succeed(up)
			if _, running := f.container(); !running || f.data() != "half" || f.marks() != "" {
				t.Fatal(running, f.data(), f.marks())
			}
		})
	}
}

// The mark is of the stack's name and engine, not of its containers: a stack
// made again under the name has it, says which restore left it, and gets on in
// its first Up. Deleting the data by hand does not take the mark away.
func TestHostApplyRestoreFailsThenDown(t *testing.T) {
	for _, settle := range []string{"restore", "accept", "accept without the volume"} {
		t.Run(settle, func(t *testing.T) {
			f := snapshotFixture{applyFixture: newApplyFixture(t)}
			f.removeVolumes()
			f.removeMarks()
			first := updated(t, f)
			broken := copyData + `; restore = List("sh", "-c", "echo half > /data/f; exit 3")`
			r := f.restore(first, broken)
			failed, err := f.apply(r, f.plan(r))
			if reasonOf(t, err) != host.ReasonSnapshotFailed {
				t.Fatal(err, failureDetail(err))
			}
			down := f.removal(host.Down, false)
			f.succeed(down)
			if ids := runEngine(t, f.env, "ps", "-aq", "--filter", "label=dill.stack="+f.stack); ids != "" {
				t.Fatal("left after down:", ids)
			}
			if settle == "accept without the volume" {
				runEngine(t, f.env, "volume", "rm", f.stack+"_data")
			}
			f.dataUnknown()
			up := f.use(applyImage, restoreData)
			_, err = f.apply(up, f.plan(up))
			var failure *host.Error
			if !errors.As(err, &failure) || len(failure.DataUnknown) != 1 || failure.DataUnknown[0].Service != "db" ||
				failure.DataUnknown[0].SnapshotID != first.ID || failure.DataUnknown[0].RequestID != failed.RequestID {
				t.Fatal(err, failureDetail(err))
			}
			want := "half"
			if settle == "restore" {
				up, want = f.restore(first, restoreData), "old"
			} else {
				up.AcceptData = []string{"db"}
			}
			if settle == "accept without the volume" {
				// The image changes, so the new, empty volume is saved first,
				// which this command cannot do.
				up.SkipSnapshots = []string{"db"}
			}
			f.succeed(up)
			if _, running := f.container(); !running || f.marks() != "" {
				t.Fatal(running, f.marks())
			}
			if settle != "accept without the volume" && f.data() != want {
				t.Fatal(f.data())
			}
		})
	}
}

// A process killed at any step of a restore leaves the data as it was, or
// marked, or restored. The next request gets to the old data from each.
func TestHostApplyRestoreKilled(t *testing.T) {
	for _, point := range []string{"restore-saved", "restore-noted", "restore-marked", "restore-stopped", "restore-removed",
		"restore-ran", "restore-restored", "restore-created", "restore-created custom", "restore-unmarked"} {
		t.Run(point, func(t *testing.T) {
			f := snapshotFixture{applyFixture: newApplyFixture(t)}
			point, custom := strings.CutSuffix(point, " custom")
			if custom {
				f.custom = f.stack + "-database"
			}
			f.removeVolumes()
			f.removeMarks()
			first := updated(t, f)
			r := f.restore(first, restoreData)
			p := f.plan(r)
			id := f.id()
			child := f.startChild(id, r, p, "DILL_APPLY_DIE_AT="+point)
			done := make(chan struct{})
			go func() { child.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(3 * time.Minute):
				child.Process.Kill()
				t.Fatal("not reached")
			}
			got, err := f.h.Status(f.ctx, id)
			if err != nil || got.Outcome != host.OutcomeUnknown {
				t.Fatal(got, err)
			}
			// What had ended before the kill was proven; nothing else is.
			ended := point == "restore-restored" || point == "restore-created" || point == "restore-unmarked"
			proven(t, got, host.VerbRestore, ended, false)
			proven(t, got, host.VerbSave, true, false)
			if _, err := f.h.Acknowledge(f.ctx, id); err != nil {
				t.Fatal(err)
			}
			switch point {
			case "restore-saved", "restore-noted":
				if f.marks() != "" || f.data() != "new" {
					t.Fatal(f.marks(), f.data())
				}
			case "restore-marked", "restore-stopped", "restore-removed", "restore-ran", "restore-restored":
				// At restore-marked the service has not been stopped yet.
				if point != "restore-marked" {
					f.dataUnknown()
				} else if f.marks() == "" {
					t.Fatal("no mark")
				}
			default:
				// The service was created on the restored data: restoring again
				// would discard what it has written since.
				if f.data() != "old" {
					t.Fatal(f.data())
				}
				again := f.restore(first, restoreData)
				if _, err := f.apply(again, f.plan(again)); reasonOf(t, err) != host.ReasonDataUnknown {
					t.Fatal(err, failureDetail(err))
				}
				start := f.removal(host.Start, true)
				if _, err := f.h.Plan(f.ctx, start); reasonOf(t, err) != host.ReasonDataUnknown {
					t.Fatal(err, failureDetail(err))
				}
				start.AcceptData = []string{"db"}
				f.succeed(start)
				if _, running := f.container(); !running || f.marks() != "" || f.data() != "old" {
					t.Fatal(running, f.marks(), f.data())
				}
				return
			}
			f.succeed(f.restore(first, restoreData))
			if _, running := f.container(); !running || f.data() != "old" || f.marks() != "" || f.helpers() != "" {
				t.Fatal(running, f.data(), f.marks(), f.helpers())
			}
		})
	}
}

// forgetRestores takes the notes of restores out of the host's records, which
// leaves the mark on the engine as all that says so.
func (f snapshotFixture) forgetRestores() {
	f.t.Helper()
	files, err := filepath.Glob(filepath.Join(f.options.StateDir, "snapshots-*.json"))
	if err != nil || len(files) != 1 {
		f.t.Fatal(files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		f.t.Fatal(err)
	}
	var records map[string]json.RawMessage
	if err := json.Unmarshal(data, &records); err != nil {
		f.t.Fatal(err)
	}
	if records["restores"] == nil {
		f.t.Fatal("no note to remove")
	}
	delete(records, "restores")
	if data, err = json.Marshal(records); err == nil {
		err = os.WriteFile(files[0], data, 0o600)
	}
	if err != nil {
		f.t.Fatal(err)
	}
}

// With the note of a late kill gone, the mark and a container are enough to
// refuse restoring over what the container may have written, stopped and set
// aside under another name included.
func TestHostApplyRestoreMarkOnly(t *testing.T) {
	f := snapshotFixture{applyFixture: newApplyFixture(t)}
	f.removeVolumes()
	f.removeMarks()
	first := updated(t, f)
	r := f.restore(first, restoreData)
	id := f.id()
	child := f.startChild(id, r, f.plan(r), "DILL_APPLY_DIE_AT=restore-created")
	done := make(chan struct{})
	go func() { child.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Minute):
		child.Process.Kill()
		t.Fatal("not reached")
	}
	if _, err := f.h.Acknowledge(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	f.forgetRestores()
	refused := func() {
		t.Helper()
		again := f.restore(first, restoreData)
		p := f.plan(again)
		if len(p.DataUnknown) != 1 || p.DataUnknown[0].Restored || !p.DataUnknown[0].ServiceCreated {
			t.Fatal(p.DataUnknown)
		}
		if !slices.ContainsFunc(p.Checks, func(c host.Check) bool {
			return c.Status == host.CheckFail && strings.Contains(c.Detail, "no record")
		}) {
			t.Fatal(p.Checks)
		}
		if _, err := f.apply(again, p); reasonOf(t, err) != host.ReasonDataUnknown {
			t.Fatal(err, failureDetail(err))
		}
		if f.data() != "old" || f.marks() == "" {
			t.Fatal(f.data(), f.marks())
		}
	}
	refused()
	runEngine(t, f.env, "stop", f.stack+"_db")
	runEngine(t, f.env, "rename", f.stack+"_db", f.stack+"_aside")
	t.Cleanup(func() { _, _ = runEngineRaw(t, f.env, "rm", "-f", f.stack+"_aside") })
	refused()
	runEngine(t, f.env, "rename", f.stack+"_aside", f.stack+"_db")

	start := f.removal(host.Start, true)
	start.AcceptData = []string{"db"}
	f.succeed(start)
	f.write("since")
	if steps := f.plan(f.restore(first, restoreData)).Snapshots; len(steps) != 2 || steps[0].Action != host.SnapshotSave {
		t.Fatal("no safety save:", steps)
	}
	f.succeed(f.restore(first, restoreData))
	if f.data() != "old" || f.marks() != "" {
		t.Fatal(f.data(), f.marks())
	}
}

// A host command's restore: only its own success is one, and nothing accepts
// the data while it may still run.
func TestHostApplyHostRestore(t *testing.T) {
	runner := &engineRunner{}
	f := snapshotFixture{applyFixture: newApplyFixtureOn(t, func(_ string, o *host.Options) { o.Snapshots = runner })}
	f.removeVolumes()
	f.removeMarks()
	runEngine(t, f.env, "pull", snapshotOtherImage)
	use := func(image string) host.Request {
		f.recipeWith(snapshotVolumes, map[string]string{"db": `image = "` + image + `"; command = List("sh", "-c", "trap 'exit 0' TERM; sleep 3600 & wait")
environment { ["K"] = read("env:VALUE") }
mounts { new VolumeMount { volume = "data"; target = "/data" } }
snapshot = new HostSnapshot { host = "zfs"; keep { count = 3 } }`})
		r := f.request()
		r.Recipe.Variables = map[string]string{"VALUE": "x"}
		r.Timeout = time.Minute
		return r
	}
	f.succeed(use(applyImage))
	runner.answer(says(host.HostSucceeded), "", "")
	f.succeed(use(snapshotOtherImage))
	first := f.records()[0]
	restore := func() host.Request {
		r := use(applyImage)
		r.Restore, r.Images = map[string]string{"db": first.ID}, map[string]string{"db": first.ImageID}
		return r
	}

	f.succeed(restore())
	if ran := runner.ran[len(runner.ran)-1]; ran.Operation != host.SnapshotOperationRestore || ran.SnapshotID != first.ID || f.marks() != "" {
		t.Fatal(ran, f.marks())
	}

	// Killed while the command runs.
	r := restore()
	r.SkipSnapshots = []string{"db"}
	id := f.id()
	started := filepath.Join(t.TempDir(), "started")
	child := f.startChild(id, r, f.plan(r), "DILL_APPLY_HOST_RUN="+started)
	ctx, cancel := context.WithTimeout(f.ctx, 2*time.Minute)
	defer cancel()
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			child.Process.Kill()
			t.Fatal("the command never started")
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	child.Wait()
	runner.answer(says(host.HostSucceeded), host.HostRunning, host.HostStopped)
	accept := use(applyImage)
	accept.AcceptData = []string{"db"}
	if _, err := f.h.Plan(f.ctx, accept); err != nil {
		t.Fatal(err)
	}
	// Not acknowledged, it is neither accepted nor restored over.
	if res, err := f.apply(accept, f.plan(accept)); err == nil || res.Outcome == host.OutcomeSucceeded || f.marks() == "" {
		t.Fatal(err, res)
	}
	if _, err := f.h.Acknowledge(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	f.succeed(accept)
	if _, running := f.container(); !running || f.marks() != "" || !runner.cancelled {
		t.Fatal(running, f.marks(), runner.cancelled)
	}
}
