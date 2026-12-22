//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// engineRunner is a host's runner that runs nothing: it answers as it is told.
type engineRunner struct {
	mu  sync.Mutex
	run func(context.Context, host.HostRun) (host.HostRunState, error)
	// before and after are what Lookup says until Cancel and after it. "" is an
	// error, as for a run it has no record of.
	before, after host.HostRunState
	cancelled     bool
	ran           []host.HostRun
}

func (r *engineRunner) answer(run func(context.Context, host.HostRun) (host.HostRunState, error), before, after host.HostRunState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.run, r.before, r.after, r.cancelled = run, before, after, false
}
func (r *engineRunner) Allowed(_ context.Context, name, _ string, _ host.SnapshotOperation) (bool, error) {
	return name == "zfs", nil
}
func (r *engineRunner) Run(ctx context.Context, run host.HostRun) (host.HostRunState, error) {
	r.mu.Lock()
	f := r.run
	r.ran = append(r.ran, run)
	r.mu.Unlock()
	return f(ctx, run)
}
func (r *engineRunner) Lookup(context.Context, string) (host.HostRunState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.before
	if r.cancelled {
		state = r.after
	}
	if state == "" {
		return "", errors.New("no record of it")
	}
	return state, nil
}
func (r *engineRunner) Cancel(context.Context, string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cancelled = true
	return nil
}

func says(state host.HostRunState) func(context.Context, host.HostRun) (host.HostRunState, error) {
	return func(context.Context, host.HostRun) (host.HostRunState, error) { return state, nil }
}

// A host command saves before an update. One not seen to stop keeps the service
// down, from the dill command too, until a run is proven to have ended or the
// operator has acknowledged the request.
func TestHostApplyHostSnapshot(t *testing.T) {
	runner := &engineRunner{}
	f := snapshotFixture{applyFixture: newApplyFixtureOn(t, func(_ string, o *host.Options) { o.Snapshots = runner })}
	f.removeVolumes()
	marker := func() string {
		t.Helper()
		return runEngine(t, f.env, "volume", "ls", "-q", "--filter", "label=dill.job-stack="+f.stack)
	}
	t.Cleanup(func() {
		if name, err := runEngineRaw(t, f.env, "volume", "ls", "-q", "--filter", "label=dill.job-stack="+f.stack); err == nil && strings.TrimSpace(string(name)) != "" {
			_, _ = runEngineRaw(t, f.env, "volume", "rm", strings.TrimSpace(string(name)))
		}
	})
	runEngine(t, f.env, "pull", snapshotOtherImage)
	use := func(image, extra string) host.Request {
		f.recipeWith(snapshotVolumes, map[string]string{"db": fmt.Sprintf(`image = %q; command = List("sh", "-c", "trap 'exit 0' TERM; sleep 3600 & wait")
environment { ["K"] = read("env:VALUE") }
mounts { new VolumeMount { volume = "data"; target = "/data" } }
snapshot = new HostSnapshot { host = "zfs"; keep { count = 3 }; %s }`, image, extra)})
		r := f.request()
		r.Recipe.Variables = map[string]string{"VALUE": "x"}
		r.Timeout = time.Minute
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
	// Refused by the dill command and by a plan of the host's.
	refused := func() {
		t.Helper()
		if _, running := f.container(); running {
			t.Fatal("the service runs")
		}
		cli := exec.Command(f.bin, "--engine", f.env, "-f", filepath.Join(f.root, "main.pkl"), "-p", f.stack, "start")
		cli.Env = append(os.Environ(), "VALUE=x")
		if out, err := cli.CombinedOutput(); err == nil || !strings.Contains(string(out), "volume rm") {
			t.Fatal("dill start beside a host command:", err, string(out))
		}
		if _, err := f.h.Plan(f.ctx, f.removal(host.Start, true)); reasonOf(t, err) != host.ReasonSnapshotFailed {
			t.Fatal(err, failureDetail(err))
		}
		if marker() == "" {
			t.Fatal("no marker")
		}
		if owned := runEngine(t, f.env, "volume", "ls", "-q", "--filter", "label=dill.stack="+f.stack); strings.Contains(owned, "dill-snapshot-") {
			t.Fatal("the marker reads as the stack's own:", owned)
		}
		if _, running := f.container(); running {
			t.Fatal("started beside a host command")
		}
	}

	succeed(use(applyImage, ""))

	runner.answer(says(host.HostSucceeded), "", "")
	succeed(use(snapshotOtherImage, ""))
	records := f.records()
	if len(records) != 1 || records[0].State != host.SnapshotSaved || records[0].Host != "zfs" || len(runner.ran) != 1 || runner.ran[0].ID != records[0].ID {
		t.Fatal(records, runner.ran)
	}
	if marker() != "" {
		t.Fatal("a marker is left")
	}

	// A run the runner refused to start fails the save: the old service runs
	// again, nothing is cancelled or looked up, and nothing is left.
	runner.answer(says(host.HostNotStarted), "", "")
	kept, _ := f.container()
	_, res, err := apply(use(applyImage, ""))
	if err == nil || res.Outcome != host.OutcomeFailed || res.Reason != host.ReasonSnapshotFailed || runner.cancelled {
		t.Fatal(err, failureDetail(err), res, runner.cancelled)
	}
	if after, running := f.container(); after != kept || !running || marker() != "" || f.records()[0].State != host.SnapshotFailed {
		t.Fatal(kept, after, running, marker(), f.records()[0])
	}
	proven(t, res, host.VerbSave, true, true)

	// A timeout that ends in a run proven stopped leaves the old service running.
	runner.answer(func(ctx context.Context, _ host.HostRun) (host.HostRunState, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}, host.HostRunning, host.HostStopped)
	before, _ := f.container()
	_, res, err = apply(use(applyImage, "timeout = 3.s"))
	if err == nil || res.Outcome != host.OutcomeFailed || res.Reason != host.ReasonSnapshotFailed {
		t.Fatal(err, failureDetail(err), res)
	}
	if after, running := f.container(); after != before || !running || marker() != "" || f.records()[0].State != host.SnapshotFailed {
		t.Fatal(before, after, running, marker(), f.records()[0])
	}
	proven(t, res, host.VerbSave, true, true)

	// Not confirmed stopped, then started on the operator's word.
	runner.answer(says(host.HostUnknown), host.HostUnknown, host.HostUnknown)
	id, res, err := apply(use(applyImage, ""))
	if err == nil || res.Outcome != host.OutcomeUnknown {
		t.Fatal(err, failureDetail(err), res)
	}
	proven(t, res, host.VerbSave, false, false)
	refused()
	if _, err := f.h.Acknowledge(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	res = succeed(f.removal(host.Start, true))
	if _, running := f.container(); !running || marker() != "" || f.records()[0].State != host.SnapshotUnknown {
		t.Fatal(running, marker(), f.records()[0])
	}
	if item := resultOf(res, host.Container, f.stack+"_db"); item == nil || !strings.Contains(item.Detail, "operator's word") {
		t.Fatal(res.Resources)
	}

	// Killed while the command runs.
	r := use(applyImage, "")
	p := f.plan(r)
	id = f.id()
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
	runner.answer(says(host.HostSucceeded), host.HostRunning, host.HostStopped)
	got, err := f.h.Status(f.ctx, id)
	if err != nil || got.Outcome != host.OutcomeUnknown {
		t.Fatal(got, err)
	}
	proven(t, got, host.VerbSave, false, false)
	refused()
	if _, err := f.h.Acknowledge(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	succeed(f.removal(host.Start, true))
	if _, running := f.container(); !running || marker() != "" || f.records()[0].State != host.SnapshotFailed {
		t.Fatal(running, marker(), f.records()[0])
	}
}

// The same for a host command, which only its marker shows once the block is
// gone.
func TestHostApplyHostSnapshotBlockRemoved(t *testing.T) {
	for _, settle := range []string{"start", "up"} {
		t.Run(settle, func(t *testing.T) {
			runner := &engineRunner{}
			f := snapshotFixture{applyFixture: newApplyFixtureOn(t, func(_ string, o *host.Options) { o.Snapshots = runner })}
			f.removeVolumes()
			t.Cleanup(func() {
				if name, err := runEngineRaw(t, f.env, "volume", "ls", "-q", "--filter", "label=dill.job-stack="+f.stack); err == nil && strings.TrimSpace(string(name)) != "" {
					_, _ = runEngineRaw(t, f.env, "volume", "rm", strings.TrimSpace(string(name)))
				}
			})
			runEngine(t, f.env, "pull", snapshotOtherImage)
			use := func(image, block string) host.Request {
				f.recipeWith(snapshotVolumes, map[string]string{"db": fmt.Sprintf(`image = %q; command = List("sh", "-c", "trap 'exit 0' TERM; sleep 3600 & wait")
environment { ["K"] = read("env:VALUE") }
mounts { new VolumeMount { volume = "data"; target = "/data" } }
%s`, image, block)})
				r := f.request()
				r.Recipe.Variables = map[string]string{"VALUE": "x"}
				r.Timeout = time.Minute
				return r
			}
			const block = `snapshot = new HostSnapshot { host = "zfs"; keep { count = 3 } }`
			r := use(applyImage, block)
			f.up(t)
			r = use(snapshotOtherImage, block)
			id, started := f.id(), filepath.Join(t.TempDir(), "started")
			child := f.startChild(id, r, f.plan(r), "DILL_APPLY_HOST_RUN="+started)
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
			runner.answer(says(host.HostSucceeded), host.HostRunning, host.HostStopped)
			if got, err := f.h.Status(f.ctx, id); err != nil || got.Outcome != host.OutcomeUnknown {
				t.Fatal(got, err)
			}

			r = use(applyImage, "")
			f.cliStartRefuses("volume rm")
			f.hostStartRefuses()
			if p := f.plan(r); !slices.ContainsFunc(p.Checks, func(c host.Check) bool { return c.ID == host.CheckSnapshot && c.Status == host.CheckFail }) {
				t.Fatal(p.Checks)
			}
			if _, err := f.h.Acknowledge(f.ctx, id); err != nil {
				t.Fatal(err)
			}
			f.cliStartRefuses("volume rm")
			if settle == "start" {
				r = f.removal(host.Start, true)
			}
			if res, err := f.apply(r, f.plan(r)); err != nil || res.Outcome != host.OutcomeSucceeded {
				t.Fatal(err, failureDetail(err), res)
			}
			left := runEngine(t, f.env, "volume", "ls", "-q", "--filter", "label=dill.job-stack="+f.stack)
			if _, running := f.container(); !running || left != "" || f.records()[0].State != host.SnapshotFailed {
				t.Fatal(running, left, f.records())
			}
		})
	}
}
