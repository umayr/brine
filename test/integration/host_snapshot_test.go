//go:build integration

package integration

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/dill/host"
)

const (
	snapshotOtherImage = "docker.io/library/busybox:1.35"
	snapshotVolumes    = `volumes { ["data"] {} ["backups"] {} }`
	// copyData saves the file the service holds into the backups volume.
	copyData = `save = List("sh", "-c", "cp /data/f /backups/$DILL_SNAPSHOT_ID"); mounts { new VolumeMount { volume = "data"; target = "/data" }; new VolumeMount { volume = "backups"; target = "/backups" } }`
)

// snapshotDB is a service serving /data, with a snapshot block run by snapshot.
func snapshotDB(image, snapshot string) string {
	return fmt.Sprintf(`image = %q; command = List("sh", "-c", "trap 'exit 0' TERM; httpd -f -p 8080 -h /data & wait")
environment { ["K"] = read("env:VALUE") }
mounts { new VolumeMount { volume = "data"; target = "/data" } }
snapshot { image = %q; keep { count = 1 }; %s }`, image, applyImage, snapshot)
}

type snapshotFixture struct {
	*applyFixture
}

func (f snapshotFixture) use(image, snapshot string) host.Request {
	f.recipeWith(snapshotVolumes, map[string]string{"db": snapshotDB(image, snapshot)})
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "x"}
	r.Timeout = time.Minute
	return r
}

func (f snapshotFixture) container() (id string, running bool) {
	f.t.Helper()
	id, state, _ := strings.Cut(runEngine(f.t, f.env, "inspect", "--format", "{{.Id}} {{.State.Running}}", f.stack+"_db"), " ")
	return id, state == "true"
}

func (f snapshotFixture) saved(id string) string {
	f.t.Helper()
	return runEngine(f.t, f.env, "run", "--rm", "-v", f.stack+"_backups:/backups", applyImage, "cat", "/backups/"+id)
}

func (f snapshotFixture) records() []host.SnapshotRecord {
	f.t.Helper()
	records, err := f.h.Snapshots(f.ctx, f.stack)
	if err != nil {
		f.t.Fatal(err, failureDetail(err))
	}
	return records
}

func (f snapshotFixture) removeVolumes() {
	// Registered after the fixture's clean-up, so it runs before it.
	f.t.Cleanup(func() {
		_, _ = runEngineRaw(f.t, f.env, "rm", "-f", f.stack+"_db")
		_, _ = runEngineRaw(f.t, f.env, "volume", "rm", "-f", f.stack+"_data", f.stack+"_backups")
	})
}

// An update saves before it changes the image; a save that fails or times out
// leaves the old service running.
func TestHostApplySnapshot(t *testing.T) {
	f := snapshotFixture{newApplyFixture(t)}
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
	item := func(res host.Result) *host.ResourceResult {
		for i := range res.Resources {
			if res.Resources[i].Resource.Kind == host.Snapshot && res.Resources[i].Verb == host.VerbSave {
				return &res.Resources[i]
			}
		}
		return nil
	}
	write := func(value string) {
		t.Helper()
		runEngine(t, f.env, "exec", f.stack+"_db", "sh", "-c", "echo "+value+" > /data/f")
	}

	res := succeed(f.use(applyImage, copyData))
	var steps []host.ResourceResult
	for _, r := range res.Resources {
		if r.Resource.Kind == host.Snapshot {
			steps = append(steps, r)
		}
	}
	if len(steps) != 1 || steps[0].State != host.ResourceNotNeeded || len(f.records()) != 0 {
		t.Fatal("a first deployment saved:", res.Resources)
	}
	write("before")

	r := f.use(snapshotOtherImage, copyData)
	if p := f.plan(r); len(p.Snapshots) != 1 || p.Snapshots[0].Service != "db" || p.Snapshots[0].Action != host.SnapshotSave {
		t.Fatal("the plan:", p.Snapshots)
	}
	res = succeed(r)
	records := f.records()
	if len(records) != 1 || records[0].State != host.SnapshotSaved || records[0].ImageID == "" {
		t.Fatal(records)
	}
	first := records[0].ID
	if step := item(res); step == nil || step.State != host.ResourceDone || step.Resource.Name != first {
		t.Fatal(res.Resources)
	}
	if got := f.saved(first); got != "before" {
		t.Fatal("saved", got)
	}

	// Replaced on the image it has, nothing is saved, and both say so.
	again := f.use(snapshotOtherImage, copyData)
	again.ForceRecreate = true
	if p := f.plan(again); len(p.Snapshots) != 1 || p.Snapshots[0].Action != host.SnapshotNotNeeded {
		t.Fatal("the plan:", p.Snapshots)
	}
	if step := item(succeed(again)); step == nil || step.State != host.ResourceNotNeeded || len(f.records()) != 1 {
		t.Fatal(step, f.records())
	}

	// A command that fails, then one that runs too long, the second with
	// rollback, which has to start again what the save stopped.
	for i, snapshot := range []string{
		`save = List("sh", "-c", "exit 3")`,
		`save = List("sleep", "300"); timeout = 3.s`,
	} {
		write("kept")
		before, _ := f.container()
		r := f.use(applyImage, snapshot)
		r.Rollback = i == 1
		res, err := f.apply(r, f.plan(r))
		if err == nil || res.Outcome != host.OutcomeFailed || res.Reason != host.ReasonSnapshotFailed {
			t.Fatal(snapshot, err, failureDetail(err), res)
		}
		if after, running := f.container(); after != before || !running {
			t.Fatal(snapshot, "the old service:", before, after, running)
		}
		if newest := f.records()[0]; newest.State != host.SnapshotFailed {
			t.Fatal(snapshot, newest)
		}
	}

	// Skipped, it is replaced with nothing saved.
	r = f.use(applyImage, `save = List("sh", "-c", "exit 3")`)
	r.SkipSnapshots = []string{"db"}
	before := len(f.records())
	if step := item(succeed(r)); step == nil || step.State != host.ResourceSkipped || len(f.records()) != before {
		t.Fatal(step, f.records())
	}

	// While running, over the stack network, as a database dump is taken. The
	// second one saved expires the first.
	write("served")
	r = f.use(snapshotOtherImage, `saveWhile = "running"; save = List("sh", "-c", "wget -qO /backups/$DILL_SNAPSHOT_ID http://db:8080/f"); mounts { new VolumeMount { volume = "backups"; target = "/backups" } }`)
	succeed(r)
	records = f.records()
	if records[0].State != host.SnapshotSaved || f.saved(records[0].ID) != "served" {
		t.Fatal(records[0])
	}
	if !slices.ContainsFunc(records, func(s host.SnapshotRecord) bool { return s.ID == first && s.State == host.SnapshotExpired }) {
		t.Fatal("the first is not expired:", records)
	}
}

// A process killed during a save leaves the request and the record unknown; the
// next update stops the command it left before saving again.
func TestHostApplySnapshotKilled(t *testing.T) {
	proxiedFixture, proxy := proxied(t)
	f := snapshotFixture{proxiedFixture}
	f.removeVolumes()
	runEngine(t, f.env, "pull", snapshotOtherImage)
	f.use(applyImage, copyData)
	f.up(t)
	runEngine(t, f.env, "exec", f.stack+"_db", "sh", "-c", "echo before > /data/f")

	r := f.use(snapshotOtherImage, `save = List("sleep", "300")`)
	p := f.plan(r)
	held := proxy.add(call(http.MethodPost, pathWait), false, 0)
	held.armed.Store(true)
	id := f.id()
	child := f.startChild(id, r, p)
	select {
	case <-held.hit:
	case <-time.After(2 * time.Minute):
		child.Process.Kill()
		t.Fatal("the save never started")
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	child.Wait()
	held.armed.Store(false)
	close(held.release)

	got, err := f.h.Status(f.ctx, id)
	if err != nil || got.Outcome != host.OutcomeUnknown || got.Reason != host.ReasonInterrupted {
		t.Fatal(got, err)
	}
	if records := f.records(); len(records) != 1 || records[0].State != host.SnapshotUnknown {
		t.Fatal(records)
	}
	if _, running := f.container(); running {
		t.Fatal("the service was not stopped for the save")
	}
	if _, err := f.h.Acknowledge(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	// The command still runs, so nothing starts the service beside it.
	for _, action := range []host.Action{host.Start, host.Restart} {
		_, err := f.h.Plan(f.ctx, f.removal(action, true))
		if reasonOf(t, err) != host.ReasonSnapshotFailed || !strings.Contains(failureDetail(err), "dill-snapshot-") {
			t.Fatal(action, err, failureDetail(err))
		}
	}
	start := exec.Command(f.bin, "--engine", f.env, "-f", filepath.Join(f.root, "main.pkl"), "-p", f.stack, "start")
	start.Env = append(os.Environ(), "VALUE=x")
	if out, err := start.CombinedOutput(); err == nil || !strings.Contains(string(out), "dill-snapshot-") {
		t.Fatal("dill start beside a running save:", err, string(out))
	}
	if _, running := f.container(); running {
		t.Fatal("started beside a running save")
	}
	r = f.use(snapshotOtherImage, copyData)
	if res, err := f.apply(r, f.plan(r)); err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, failureDetail(err), res)
	}
	records := f.records()
	if records[0].State != host.SnapshotSaved || f.saved(records[0].ID) != "before" {
		t.Fatal(records)
	}
	if left := runEngine(t, f.env, "ps", "-a", "--filter", "label=dill.job-stack="+f.stack, "--format", "{{.Names}}"); left != "" {
		t.Fatal("containers left:", left)
	}
}
