//go:build integration

package integration

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// A host command removes a stored snapshot. One not seen to end holds back the
// next save and removal of the service, and nothing that only starts it.
func TestHostApplyHostSnapshotRemove(t *testing.T) {
	runner := &engineRunner{}
	f := snapshotFixture{applyFixture: newApplyFixtureOn(t, func(_ string, o *host.Options) { o.Snapshots = runner })}
	f.removeVolumes()
	markers := func() []string {
		t.Helper()
		return strings.Fields(runEngine(t, f.env, "volume", "ls", "-q", "--filter", "label=dill.job-stack="+f.stack))
	}
	t.Cleanup(func() {
		out, err := runEngineRaw(t, f.env, "volume", "ls", "-q", "--filter", "label=dill.job-stack="+f.stack)
		if err == nil {
			for _, name := range strings.Fields(string(out)) {
				_, _ = runEngineRaw(t, f.env, "volume", "rm", name)
			}
		}
	})
	runEngine(t, f.env, "pull", snapshotOtherImage)
	use := func(image string, remove bool) host.Request {
		f.recipeWith(snapshotVolumes, map[string]string{"db": fmt.Sprintf(`image = %q; command = List("sh", "-c", "trap 'exit 0' TERM; sleep 3600 & wait")
environment { ["K"] = read("env:VALUE") }
mounts { new VolumeMount { volume = "data"; target = "/data" } }
snapshot = new HostSnapshot { host = "zfs"; remove = true; keep { count = 1 } }`, image)})
		r := f.request()
		r.Recipe.Variables = map[string]string{"VALUE": "x"}
		r.Timeout = time.Minute
		r.RemoveSnapshots = remove
		return r
	}
	apply := func(r host.Request) (string, host.Result, error) {
		t.Helper()
		id := f.id()
		res, err := f.h.Apply(f.ctx, host.ApplyRequest{RequestID: id, Request: r, Digest: f.plan(r).Digest}, nil)
		return id, res, err
	}
	succeed := func(r host.Request) host.Result {
		t.Helper()
		_, res, err := apply(r)
		if err != nil || res.Outcome != host.OutcomeSucceeded {
			t.Fatal(err, failureDetail(err), res)
		}
		return res
	}
	state := func(id string) host.SnapshotState {
		t.Helper()
		for _, record := range f.records() {
			if record.ID == id {
				return record.State
			}
		}
		t.Fatal("no record of", id, f.records())
		return ""
	}
	// Each update saves, and the save before it expires.
	images, updates := []string{applyImage, snapshotOtherImage}, 0
	update := func() (expired string) {
		t.Helper()
		runner.answer(says(host.HostSucceeded), "", "")
		updates++
		succeed(use(images[updates%2], false))
		for _, record := range f.records() {
			if record.State == host.SnapshotExpired {
				return record.ID
			}
		}
		return ""
	}

	succeed(use(applyImage, false))
	update()
	first := update()
	current := images[updates%2]
	if state(first) != host.SnapshotExpired {
		t.Fatal(f.records())
	}

	// Refused by the runner before it started: as it was, and nothing left.
	runner.answer(says(host.HostNotStarted), "", "")
	succeed(use(current, true))
	if state(first) != host.SnapshotExpired || len(markers()) != 0 {
		t.Fatal(f.records(), markers())
	}

	runner.answer(says(host.HostSucceeded), "", "")
	succeed(use(current, true))
	if run := runner.ran[len(runner.ran)-1]; state(first) != host.SnapshotRemoved || run.Operation != host.SnapshotOperationRemove ||
		run.SnapshotID != first || run.ID == first || len(markers()) != 0 {
		t.Fatal(f.records(), runner.ran, markers())
	}

	// Not seen to end.
	second := update()
	current = images[updates%2]
	runner.answer(says(host.HostUnknown), host.HostUnknown, host.HostUnknown)
	succeed(use(current, true))
	if state(second) != host.SnapshotRemoveUnknown || len(markers()) != 1 || !strings.HasSuffix(markers()[0], "-remove") {
		t.Fatal(f.records(), markers())
	}
	// Starting the service does not wait for it, from here or the dill command.
	start := exec.Command(f.bin, "--engine", f.env, "-f", filepath.Join(f.root, "main.pkl"), "-p", f.stack, "start")
	start.Env = append(os.Environ(), "VALUE=x")
	if out, err := start.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	succeed(f.removal(host.Start, true))
	// Another removal does, and so does a save: the old service runs on.
	ran := len(runner.ran)
	succeed(use(current, true))
	before, _ := f.container()
	other := images[(updates+1)%2]
	_, res, err := apply(use(other, false))
	if err == nil || res.Reason != host.ReasonSnapshotFailed || len(runner.ran) != ran {
		t.Fatal(err, failureDetail(err), res, runner.ran)
	}
	if after, running := f.container(); after != before || !running || state(second) != host.SnapshotRemoveUnknown || len(markers()) != 1 {
		t.Fatal(before, after, running, f.records(), markers())
	}
	// Proven stopped, it is past.
	runner.answer(says(host.HostSucceeded), host.HostRunning, host.HostStopped)
	succeed(use(current, true))
	if state(second) != host.SnapshotRemoved || len(markers()) != 0 {
		t.Fatal(f.records(), markers())
	}

	// Killed while the command runs.
	third := update()
	current = images[updates%2]
	r := use(current, true)
	p := f.plan(r)
	id := f.id()
	started := filepath.Join(t.TempDir(), "started")
	child := f.startChild(id, r, p, "DILL_APPLY_HOST_RUN="+started)
	for deadline := time.After(2 * time.Minute); ; {
		if _, err := os.Stat(started); err == nil {
			break
		}
		select {
		case <-deadline:
			child.Process.Kill()
			t.Fatal("the command never started")
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	child.Wait()
	if got, err := f.h.Status(context.Background(), id); err != nil || got.Outcome != host.OutcomeUnknown {
		t.Fatal(got, err)
	}
	if state(third) != host.SnapshotRemoveUnknown || len(markers()) != 1 {
		t.Fatal(f.records(), markers())
	}
	if _, err := f.h.Acknowledge(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	runner.answer(says(host.HostSucceeded), host.HostRunning, host.HostStopped)
	succeed(use(current, true))
	if state(third) != host.SnapshotRemoved || len(markers()) != 0 {
		t.Fatal(f.records(), markers())
	}
}
