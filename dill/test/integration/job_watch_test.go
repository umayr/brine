//go:build integration

package integration

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// The watcher brings started runs to their end on a real engine: it reads how
// each ended from its container, keeps its log without known values, starts an
// attempt and a follower, and stops what it has to.
func TestHostWatchJobs(t *testing.T) {
	f := newApplyFixture(t)
	t.Cleanup(func() {
		// down keeps a job's container, which is on the stack's network.
		for _, id := range strings.Fields(runEngine(t, f.env, "ps", "-aq", "--filter", "label=dill.job-stack="+f.stack)) {
			runEngine(t, f.env, "rm", "-f", id)
		}
	})
	job := func(name, script, more string) string {
		return `["` + name + `"] { image = "` + applyImage + `"; command { "sh"; "-c"; ` + script + ` }; ` + more + ` } `
	}
	forever := `"trap 'exit 0' TERM; echo begun; while true; do sleep 1; done"`
	f.recipeWith(`jobs { `+
		job("first", `"echo token=$TOKEN; echo argument=" + read("env:VALUE")`, `environment { ["TOKEN"] = read("env:VALUE") }`)+
		job("then", `"echo made it"`, `afterJobs { "first" }; dependsOn { "db" }`)+
		job("bad", `"echo no; exit 3"`, "")+
		job("late", forever, "timeout = 3.s")+
		job("twice", `"echo tried; exit 1"`, "attempts = 2")+
		job("slow", forever, "")+
		// The last line is not finished while it runs.
		job("chatty", `"trap 'exit 0' TERM; echo token=$TOKEN; printf half=$TOKEN; while true; do sleep 1; done"`, `environment { ["TOKEN"] = read("env:VALUE") }`)+
		job("alone", `"sleep 3; echo unwatched"`, "")+
		`}`, map[string]string{"db": sleeper("")})
	const value = "planted-value-one"
	variables := map[string]string{"VALUE": value}
	up := f.request()
	up.Recipe.Variables = variables
	if res, err := f.apply(up, f.plan(up)); err != nil {
		t.Fatal(err, failureDetail(err), res)
	}
	start := func(name string) string {
		t.Helper()
		request := f.request()
		request.Action, request.JobName, request.Timeout = host.JobStart, name, 0
		request.Recipe.Variables = variables
		reviewed, id := f.plan(request), f.id()
		res, err := f.h.Apply(f.ctx, host.ApplyRequest{RequestID: id, Request: request, Digest: reviewed.Digest}, nil)
		if err != nil || res.Outcome != host.OutcomeSucceeded {
			t.Fatal(name, err, failureDetail(err), res)
		}
		return id
	}
	watch := func(h *host.Host) (stop func()) {
		ctx, cancel := context.WithCancel(f.ctx)
		over := make(chan error, 1)
		go func() { over <- h.WatchJobs(ctx) }()
		stopped := false
		stop = func() {
			if stopped {
				return
			}
			stopped = true
			cancel()
			var failure *host.Error
			if err := <-over; !errors.As(err, &failure) || failure.Reason != host.ReasonCancelled {
				t.Error("the watcher ended with", err, failureDetail(err))
			}
		}
		t.Cleanup(stop)
		return stop
	}
	// ended waits for the newest run of the job, and reads its log.
	ended := func(h *host.Host, name string, state host.JobRunState) (host.JobRunRecord, string) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(200 * time.Millisecond) {
			runs, err := h.JobRuns(f.ctx, f.stack, name)
			if err != nil || len(runs) == 0 {
				t.Fatal(name, runs, err)
			}
			run := runs[0]
			if !run.State.Ended() {
				if time.Now().After(deadline) {
					t.Fatalf("%s did not end: %+v", name, run)
				}
				continue
			}
			if run.State != state || run.Log != host.JobLogKept {
				t.Fatalf("%s: %+v", name, run)
			}
			text, _, err := h.JobLog(f.ctx, f.stack, name, run.ID)
			if err != nil || strings.Contains(text, value) {
				t.Fatalf("%s: %q %v", name, text, err)
			}
			return run, text
		}
	}
	container := func(run string) string {
		return strings.TrimSpace(runEngine(t, f.env, "ps", "-aq", "--no-trunc", "--filter", "label=dill.job-run="+run))
	}
	stop := watch(f.h)

	start("then")
	if _, text := ended(f.h, "first", host.JobRunSucceeded); text != "token=[redacted]\nargument=[redacted]" {
		t.Fatalf("%q", text)
	}
	if run, text := ended(f.h, "then", host.JobRunSucceeded); text != "made it" || run.ExitCode == nil || *run.ExitCode != 0 {
		t.Fatalf("%q %+v", text, run)
	}

	start("bad")
	if run, text := ended(f.h, "bad", host.JobRunFailed); run.Reason != host.ReasonExited || run.ExitCode == nil || *run.ExitCode != 3 || text != "no" {
		t.Fatalf("%q %+v", text, run)
	}

	start("late")
	if run, _ := ended(f.h, "late", host.JobRunFailed); run.Reason != host.ReasonTimeout || run.Length() < 3*time.Second {
		t.Fatalf("%+v", run)
	}

	start("twice")
	if run, text := ended(f.h, "twice", host.JobRunFailed); run.Attempt != 2 || run.Reason != host.ReasonExited || text != "tried\ntried" {
		t.Fatalf("%q %+v", text, run)
	}

	// Its log is read while it runs.
	id := start("slow")
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
		text, state, err := f.h.JobLog(f.ctx, f.stack, "slow", id)
		if err == nil && state == host.JobLogKept && text == "begun" {
			break
		}
		var failure *host.Error
		if err != nil && (!errors.As(err, &failure) || failure.Reason != host.ReasonNotFound) || time.Now().After(deadline) {
			t.Fatalf("the log of slow as it runs: %q %q %v %s", text, state, err, failureDetail(err))
		}
	}
	// And that of one that has a known value in what it wrote.
	id2 := start("chatty")
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
		text, _, err := f.h.JobLog(f.ctx, f.stack, "chatty", id2)
		if strings.Contains(text, value) {
			t.Fatal("a value is in the log as it runs")
		}
		if err == nil && text == "token=[redacted]" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the log of chatty as it runs: %q %v %s", text, err, failureDetail(err))
		}
	}
	if err := f.h.StopJobRun(f.ctx, f.stack, id2, "a test"); err != nil {
		t.Fatal(err, failureDetail(err))
	}
	ended(f.h, "chatty", host.JobRunStopped)
	if err := f.h.StopJobRun(f.ctx, f.stack, id, "a test"); err != nil {
		t.Fatal(err, failureDetail(err))
	}
	if run, text := ended(f.h, "slow", host.JobRunStopped); run.StoppedBy != "a test" || text != "begun" {
		t.Fatalf("%q %+v", text, run)
	}

	// It ends with nobody watching, and another Host reads how.
	stop()
	id = start("alone")
	runEngine(t, f.env, "wait", container(id))
	other, err := host.Open(f.ctx, f.options)
	if err != nil {
		t.Fatal(err, failureDetail(err))
	}
	t.Cleanup(func() { other.Close() })
	watch(other)
	if run, text := ended(other, "alone", host.JobRunSucceeded); text != "unwatched" || run.ID != id {
		t.Fatalf("%q %+v", text, run)
	}
}
