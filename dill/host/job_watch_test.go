//go:build linux || darwin

package host_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// report needs the database; %s is more of its settings.
const watchRecipe = `amends "../dill.pkl"
engine = "docker"
jobs { ["report"] { image = "busybox"; command { "true" }; trigger = "manual"; dependsOn { "db" }; %s } }
services { ["db"] { image = "busybox"; healthcheck { test { "true" } } } }
`

func watchRig(t *testing.T, settings string) *upRig {
	t.Helper()
	r := startRig(t, fmt.Sprintf(watchRecipe, settings))
	r.set(func(e *upEngine) { e.logs = "working\ndone\n" })
	return r
}

// watchJobs runs a watcher until the returned function, or the test, ends it.
func watchJobs(t *testing.T, h *host.Host) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	over := make(chan error, 1)
	go func() { over <- h.WatchJobs(ctx) }()
	stop = sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-over:
			var failure *host.Error
			if !errors.As(err, &failure) || failure.Reason != host.ReasonCancelled {
				t.Error("the watcher ended with ", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("the watcher did not end")
		}
	})
	t.Cleanup(stop)
	return stop
}

func (r *upRig) watchJobs() (stop func()) { return watchJobs(r.t, r.h) }

func eventually(t *testing.T, what string, is func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !is(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never: ", what)
		}
	}
}

// latest is the newest run of the job, read without asking the engine.
func (r *upRig) latest(job string) host.JobRunRecord {
	r.t.Helper()
	runs, err := r.h.KeptRuns("app")
	if err != nil {
		r.t.Fatal(err)
	}
	if len(runs[job]) == 0 {
		return host.JobRunRecord{}
	}
	return runs[job][len(runs[job])-1]
}

func (r *upRig) await(job, what string, is func(host.JobRunRecord) bool) (run host.JobRunRecord) {
	r.t.Helper()
	defer func() {
		if r.t.Failed() {
			r.t.Logf("%s: %+v", job, run)
		}
	}()
	eventually(r.t, job+" "+what, func() bool { run = r.latest(job); return is(run) })
	return run
}

func (r *upRig) ran(job string) host.JobRunRecord {
	r.t.Helper()
	return r.await(job, "ends", func(run host.JobRunRecord) bool { return run.ID != "" && run.State.Ended() })
}

func (r *upRig) runs(job string, attempt int) host.JobRunRecord {
	r.t.Helper()
	return r.await(job, "runs", func(run host.JobRunRecord) bool { return run.State == host.JobRunRunning && run.Attempt == attempt })
}

// finish ends the job's container by itself.
func (r *upRig) finish(job string, code int, oom bool) {
	r.set(func(e *upEngine) {
		c := e.find(jobContainer(job))
		c.status, c.end, c.finishedAt = "exited", &upEnd{code: code, oom: oom}, e.now()
	})
}

func (r *upRig) logOf(job string, run host.JobRunRecord) string {
	r.t.Helper()
	text, err := r.h.JobLog(context.Background(), "app", job, run.ID)
	if err != nil {
		r.t.Fatal(job, ": ", err)
	}
	return text
}

func (r *upRig) stopRun(job string) error {
	return r.h.StopJobRun(context.Background(), "app", r.latest(job).ID, "made-up person")
}

func TestWatchJobsRecordsHowARunEnded(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		settings string
		code     int
		oom      bool
		state    host.JobRunState
		reason   host.Reason
	}{
		"success":                         {state: host.JobRunSucceeded},
		"failure":                         {code: 3, state: host.JobRunFailed, reason: host.ReasonExited},
		"a code of its own":               {settings: "successExitCodes { 3 }", code: 3, state: host.JobRunSucceeded},
		"zero is not among its codes":     {settings: "successExitCodes = new Listing { 3 }", state: host.JobRunFailed, reason: host.ReasonExited},
		"out of memory":                   {code: 137, oom: true, state: host.JobRunFailed, reason: host.ReasonOutOfMemory},
		"out of memory, a successful end": {oom: true, state: host.JobRunSucceeded},
		"end lost":                        {code: -1, state: host.JobRunUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := watchRig(t, tc.settings)
			r.startJob()
			r.watchJobs()
			r.finish("report", tc.code, tc.oom)
			run, container := r.ran("report"), r.job("report")
			if run.State != tc.state || run.Reason != tc.reason || run.Attempt != 1 || run.Log != host.JobLogKept || run.WaitsFor != nil {
				t.Fatalf("%+v", run)
			}
			if run.Started.Format(time.RFC3339Nano) != container.startedAt || run.Ended.Format(time.RFC3339Nano) != container.finishedAt {
				t.Fatal(run.Started, run.Ended, container.startedAt, container.finishedAt)
			}
			if (run.ExitCode == nil) != (tc.code < 0) || run.ExitCode != nil && *run.ExitCode != tc.code {
				t.Fatal(run.ExitCode)
			}
			if text := r.logOf("report", run); text != "working\ndone" {
				t.Fatalf("%q", text)
			}
		})
	}
}

func TestWatchJobsCannotTellOfAContainerThatIsGone(t *testing.T) {
	t.Parallel()
	r := watchRig(t, "attempts = 2")
	r.startJob()
	r.watchJobs()
	r.set(func(e *upEngine) {
		c := e.find(jobContainer("report"))
		c.status = "removed"
		delete(e.containers, c.id)
	})
	run := r.ran("report")
	if run.State != host.JobRunUnknown || run.Reason != "" || run.ExitCode != nil || run.Log != host.JobLogUnavailable || run.Attempt != 1 {
		t.Fatalf("%+v", run)
	}
}

func TestWatchJobsStopsAtTheTimeout(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ago   time.Duration // the start
		ended bool          // by itself, before anyone watched
		stops int
	}{
		"while watched":               {ago: 59900 * time.Millisecond, stops: 1},
		"passed while nobody watched": {ago: 2 * time.Minute, stops: 1},
		"ended long, unwatched":       {ago: 2 * time.Minute, ended: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := watchRig(t, "timeout = 60.s")
			r.set(func(e *upEngine) {
				e.realTime = true
				e.started = func(c *upContainer) {
					if c.labels["dill.job-stack"] != "" {
						c.startedAt = time.Now().Add(-tc.ago).UTC().Format(time.RFC3339Nano)
					}
				}
			})
			r.startJob()
			if tc.ended {
				r.finish("report", 0, false)
			}
			r.engine.arm(0, "")
			r.watchJobs()
			run := r.ran("report")
			// The fake's container exits zero when it is stopped.
			if run.State != host.JobRunFailed || run.Reason != host.ReasonTimeout || run.Length() < time.Minute || run.Log != host.JobLogKept {
				t.Fatalf("%+v", run)
			}
			if stops := r.changes(); len(stops) != tc.stops {
				t.Fatal(stops)
			}
		})
	}
}

func TestWatchJobsStartsAFailedAttemptAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		second int
		state  host.JobRunState
	}{
		"then succeeds": {state: host.JobRunSucceeded},
		"and fails":     {second: 1, state: host.JobRunFailed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := watchRig(t, "attempts = 2")
			id := r.startJob()
			container := r.job("report").id
			r.watchJobs()
			r.finish("report", 1, false)
			r.runs("report", 2)
			r.finish("report", tc.second, false)
			run := r.ran("report")
			if run.ID != id || run.State != tc.state || run.Attempt != 2 || run.Log != host.JobLogKept || *run.ExitCode != tc.second {
				t.Fatalf("%+v", run)
			}
			if now := r.job("report"); now.id != container || now.starts != 2 {
				t.Fatal(now.starts)
			}
		})
	}
}

// An attempt that cannot be made leaves the log of those that were.
func TestWatchJobsKeepsTheLogOfARunThatCannotGoOn(t *testing.T) {
	t.Parallel()
	r := watchRig(t, "attempts = 2")
	r.startJob()
	r.set(func(e *upEngine) { e.find("app_db").status = "exited" })
	r.watchJobs()
	r.finish("report", 1, false)
	run := r.ran("report")
	if run.State != host.JobRunFailed || run.Reason != host.ReasonUnhealthy || run.Attempt != 1 || run.Log != host.JobLogKept || run.Started.IsZero() {
		t.Fatalf("%+v", run)
	}
}

// follows is the chain's run once the one before it runs.
func (r *upRig) follows(job string) {
	r.t.Helper()
	r.await(job, "follows", func(run host.JobRunRecord) bool { return run.State == host.JobRunRunning })
}

func TestWatchJobsRunsAChain(t *testing.T) {
	t.Parallel()
	r := startRig(t, startChainRecipe)
	r.startJob()
	r.watchJobs()
	// prepare has 3 among its successful codes.
	for i, job := range startChain {
		r.follows(job)
		for _, later := range startChain[i+1:] {
			if run := r.latest(later); run.State != host.JobRunWaiting || r.job(later).starts != 0 {
				t.Fatalf("%+v", run)
			}
		}
		code := 0
		if job == "prepare" {
			code = 3
		}
		r.finish(job, code, false)
		if run := r.ran(job); run.State != host.JobRunSucceeded {
			t.Fatalf("%+v", run)
		}
	}
	for _, job := range startChain {
		if starts := r.job(job).starts; starts != 1 {
			t.Fatal(job, starts)
		}
	}
}

func TestWatchJobsFailsWhatFollowsAFailedRun(t *testing.T) {
	t.Parallel()
	r := startRig(t, startChainRecipe)
	r.startJob()
	r.watchJobs()
	r.finish("prepare", 3, false)
	r.follows("migrate")
	r.finish("migrate", 1, false)
	run := r.ran("report")
	if first := r.latest("migrate"); first.State != host.JobRunFailed || first.Reason != host.ReasonExited {
		t.Fatalf("%+v", first)
	}
	if run.State != host.JobRunFailed || run.Reason != host.ReasonJobFailed || run.About == nil ||
		*run.About != (host.Resource{Kind: host.JobRun, Name: "migrate"}) || run.WaitsFor != nil || !run.Started.IsZero() {
		t.Fatalf("%+v", run)
	}
	eventually(t, "the container of report is removed", func() bool { return r.job("report").id == "" })
}

func TestWatchJobsWaitsForAService(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		then  func(*upRig)
		state host.JobRunState
	}{
		"that becomes ready": {state: host.JobRunRunning, then: func(r *upRig) {
			r.set(func(e *upEngine) { e.health = func(*upContainer) string { return "healthy" } })
		}},
		"that never does": {state: host.JobRunFailed, then: func(r *upRig) {
			if err := r.h.AgeJobRun("app", "report", time.Hour); err != nil {
				r.t.Fatal(err)
			}
		}},
		"that is stopped": {state: host.JobRunFailed, then: func(r *upRig) {
			r.set(func(e *upEngine) { e.find("app_db").status = "exited" })
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := watchRig(t, "")
			r.set(func(e *upEngine) { e.health = func(*upContainer) string { return "starting" } })
			r.startJob()
			r.watchJobs()
			time.Sleep(50 * time.Millisecond)
			db := host.Resource{Kind: host.Container, Name: "app_db", Service: "db"}
			if run := r.latest("report"); run.State != host.JobRunWaiting || run.WaitsFor == nil || *run.WaitsFor != db {
				t.Fatalf("%+v", run)
			}
			tc.then(r)
			run := r.await("report", "moves", func(run host.JobRunRecord) bool { return run.State != host.JobRunWaiting })
			if run.State != tc.state || run.WaitsFor != nil {
				t.Fatalf("%+v", run)
			}
			if tc.state == host.JobRunRunning {
				return
			}
			if run.Reason != host.ReasonUnhealthy || run.About == nil || *run.About != db || run.Detail == "" || run.Log != host.JobLogNone {
				t.Fatalf("%+v", run)
			}
			eventually(t, "its container is removed", func() bool { return r.job("report").id == "" })
		})
	}
}

func TestStopJobRun(t *testing.T) {
	t.Parallel()
	stopped := func(t *testing.T, r *upRig, jobs ...string) {
		t.Helper()
		for _, job := range jobs {
			run := r.ran(job)
			if run.State != host.JobRunStopped || run.StoppedBy != "made-up person" || run.Reason != "" || run.WaitsFor != nil {
				t.Fatalf("%s: %+v", job, run)
			}
		}
	}
	t.Run("running", func(t *testing.T) {
		t.Parallel()
		r := startRig(t, startChainRecipe)
		r.set(func(e *upEngine) { e.logs = "half done\n" })
		r.startJob()
		r.watchJobs()
		if err := r.stopRun("prepare"); err != nil {
			t.Fatal(err)
		}
		stopped(t, r, startChain...)
		// It exits zero, which would not be success here, and is stopped whatever
		// the code says.
		first := r.latest("prepare")
		if first.ExitCode == nil || first.Log != host.JobLogKept || r.logOf("prepare", first) != "half done" {
			t.Fatalf("%+v", first)
		}
		eventually(t, "the containers that never ran are removed", func() bool { return r.job("migrate").id == "" && r.job("report").id == "" })
	})
	t.Run("waiting", func(t *testing.T) {
		t.Parallel()
		r := startRig(t, startChainRecipe)
		r.startJob()
		// At once, with nobody watching.
		if err := r.stopRun("migrate"); err != nil {
			t.Fatal(err)
		}
		for _, job := range []string{"migrate", "report"} {
			if run := r.latest(job); run.State != host.JobRunStopped || run.StoppedBy != "made-up person" || r.job(job).id != "" {
				t.Fatalf("%s: %+v", job, run)
			}
		}
		if run := r.latest("prepare"); run.State != host.JobRunRunning {
			t.Fatalf("%+v", run)
		}
		r.watchJobs()
		r.finish("prepare", 3, false)
		if run := r.ran("prepare"); run.State != host.JobRunSucceeded {
			t.Fatalf("%+v", run)
		}
	})
	t.Run("waiting for another attempt", func(t *testing.T) {
		t.Parallel()
		r := watchRig(t, "attempts = 2")
		r.startJob()
		r.set(func(e *upEngine) { e.health = func(*upContainer) string { return "starting" } })
		r.watchJobs()
		r.finish("report", 1, false)
		r.await("report", "waits", func(run host.JobRunRecord) bool { return run.State == host.JobRunWaiting && run.WaitsFor != nil })
		if err := r.stopRun("report"); err != nil {
			t.Fatal(err)
		}
		stopped(t, r, "report")
		if run := r.latest("report"); run.Log != host.JobLogKept || run.Attempt != 1 {
			t.Fatalf("%+v", run)
		}
	})
	t.Run("refusals", func(t *testing.T) {
		t.Parallel()
		r := watchRig(t, "")
		id := r.startJob()
		refused := func(err error, reason host.Reason) {
			t.Helper()
			if failure, ok := errors.AsType[*host.Error](err); !ok || failure.Reason != reason {
				t.Fatal(err, ", not ", reason)
			}
		}
		ctx := context.Background()
		refused(r.h.StopJobRun(ctx, "app", id, strings.Repeat("a", 201)), host.ReasonInvalidRequest)
		refused(r.h.StopJobRun(ctx, "app", id, ""), host.ReasonInvalidRequest)
		refused(r.h.StopJobRun(ctx, "app", newID(), "me"), host.ReasonNotFound)
		refused(r.h.StopJobRun(ctx, "blog", id, "me"), host.ReasonNotFound)
		if run := r.latest("report"); run.StoppedBy != "" {
			t.Fatalf("%+v", run)
		}
		r.watchJobs()
		by := strings.Repeat("a", 200)
		if err := r.h.StopJobRun(ctx, "app", id, by); err != nil {
			t.Fatal(err)
		}
		if run := r.ran("report"); run.State != host.JobRunStopped || run.StoppedBy != by {
			t.Fatalf("%+v", run)
		}
		refused(r.h.StopJobRun(ctx, "app", id, "me"), host.ReasonInvalidRequest)
	})
	t.Run("with the engine away", func(t *testing.T) {
		t.Parallel()
		r := startRig(t, startChainRecipe)
		r.startJob()
		r.watchJobs()
		r.set(func(e *upEngine) { e.breaks = func(string, string) fault { return faultFail } })
		// The one that runs is wished stopped, the one that waits is.
		err := r.stopRun("prepare")
		if err == nil {
			t.Fatal("no word of the engine")
		}
		time.Sleep(100 * time.Millisecond)
		if run := r.latest("prepare"); run.State != host.JobRunRunning || run.StoppedBy != "made-up person" {
			t.Fatalf("%+v", run)
		}
		r.set(func(e *upEngine) { e.breaks = nil })
		stopped(t, r, startChain...)
	})
	t.Run("a waiting run with the engine away", func(t *testing.T) {
		t.Parallel()
		r := startRig(t, startChainRecipe)
		r.startJob()
		r.set(func(e *upEngine) { e.breaks = func(string, string) fault { return faultFail } })
		if err := r.stopRun("migrate"); err != nil {
			t.Fatal(err)
		}
		if run := r.latest("report"); run.State != host.JobRunStopped {
			t.Fatalf("%+v", run)
		}
	})
}

func TestWatchJobsWaitsForTheStack(t *testing.T) {
	t.Parallel()
	for name, hold := range map[string]func(*upRig) (func(), error){
		"busy": func(r *upRig) (func(), error) { return r.h.HoldStack("app") },
		"blocked": func(r *upRig) (func(), error) {
			accept, err := r.h.BlockStack("app", newID())
			return func() {
				if err := accept(); err != nil {
					r.t.Error(err)
				}
			}, err
		},
		"moving": func(r *upRig) (func(), error) {
			done, err := r.h.MarkMoving("app")
			return func() {
				if err := done(); err != nil {
					r.t.Error(err)
				}
			}, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := watchRig(t, "")
			r.set(func(e *upEngine) { e.health = func(*upContainer) string { return "starting" } })
			r.startJob()
			release, err := hold(r)
			if err != nil {
				t.Fatal(err)
			}
			r.set(func(e *upEngine) { e.health = func(*upContainer) string { return "healthy" } })
			r.watchJobs()
			time.Sleep(100 * time.Millisecond)
			if run := r.latest("report"); run.State != host.JobRunWaiting || r.job("report").starts != 0 {
				t.Fatalf("%+v", run)
			}
			release()
			r.runs("report", 1)
		})
	}
}

func TestWatchJobsChangesNothingWhileTheEngineIsAway(t *testing.T) {
	t.Parallel()
	r := startRig(t, startChainRecipe)
	r.startJob()
	r.watchJobs()
	r.runs("prepare", 1)
	r.set(func(e *upEngine) { e.breaks = func(string, string) fault { return faultFail } })
	kept, err := r.h.ReadKeptJobs("app")
	if err != nil {
		t.Fatal(err)
	}
	r.finish("prepare", 3, false)
	time.Sleep(200 * time.Millisecond)
	if now, err := r.h.ReadKeptJobs("app"); err != nil || now != kept {
		t.Fatal("changed: ", err, now)
	}
	r.set(func(e *upEngine) { e.breaks = nil })
	if run := r.ran("prepare"); run.State != host.JobRunSucceeded {
		t.Fatalf("%+v", run)
	}
	r.follows("migrate")
}

// A watcher that starts while the engine is away waits for it.
func TestWatchJobsStartsWithTheEngineAway(t *testing.T) {
	t.Parallel()
	r := watchRig(t, "")
	r.startJob()
	r.finish("report", 0, false)
	r.set(func(e *upEngine) { e.breaks = func(string, string) fault { return faultFail } })
	r.watchJobs()
	time.Sleep(100 * time.Millisecond)
	r.set(func(e *upEngine) { e.breaks = nil })
	if run := r.ran("report"); run.State != host.JobRunSucceeded {
		t.Fatalf("%+v", run)
	}
}

func TestWatchJobsSkipsDamagedRecords(t *testing.T) {
	t.Parallel()
	r := watchRig(t, "")
	r.startJob()
	cut := []byte(`{"version":1,"engine":"`)
	bad := fmt.Appendf(nil, `{"version":1,"engine":%q,"stack":"blog","jobs":{"sync":null}}`, r.h.EngineSeen())
	for stack, data := range map[string][]byte{"shop": cut, "blog": bad} {
		if err := r.h.WriteKeptJobs(stack, data); err != nil {
			t.Fatal(err)
		}
	}
	r.watchJobs()
	r.finish("report", 0, false)
	if run := r.ran("report"); run.State != host.JobRunSucceeded {
		t.Fatalf("%+v", run)
	}
	for stack, data := range map[string][]byte{"shop": cut, "blog": bad} {
		if kept, err := r.h.ReadKeptJobs(stack); err != nil || kept != string(data) {
			t.Fatal("written over: ", err, kept)
		}
	}
}

func TestASecondJobWatcherWaitsItsTurn(t *testing.T) {
	t.Parallel()
	r := watchRig(t, "attempts = 2")
	r.startJob()
	first := r.watchJobs()
	// So that the first has the lock.
	r.finish("report", 1, false)
	r.runs("report", 2)
	r.watchJobs()
	time.Sleep(50 * time.Millisecond)
	r.finish("report", 0, false)
	r.ran("report")
	if starts := r.job("report").starts; starts != 2 {
		t.Fatal(starts)
	}
	first()
	id := r.startJob()
	r.finish("report", 0, false)
	if run := r.ran("report"); run.ID != id || run.State != host.JobRunSucceeded {
		t.Fatalf("%+v", run)
	}
}

func TestARunningRunIsNotStartedByAJobOrAHook(t *testing.T) {
	t.Parallel()
	const recipe = `amends "../dill.pkl"
engine = "docker"
jobs { ["migrate"] { image = "busybox"; command { "true" }; attempts = 2; dependsOn { "db" } } }
services {
  ["db"] { image = "busybox"; healthcheck { test { "true" } } }
  ["web"] { image = "busybox:" + read("env:VERSION"); hooks { beforeUp { ["migrate"] {} } } }
}
`
	r := newUpRig(t, recipe, nil)
	r.timeout = unhurried
	r.engine.health = func(*upContainer) string { return "healthy" }
	r.up()
	r.set(func(e *upEngine) { e.hangs = func(c *upContainer) bool { return c.labels["dill.job-stack"] != "" } })
	request, err := r.planJob(host.JobStart, "migrate")
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	if res, err := r.applyJob(request); err != nil {
		t.Fatal(err, detailOf(err), res)
	}
	// Waiting to be started again, its container has ended as a failed job does.
	r.set(func(e *upEngine) { e.health = func(*upContainer) string { return "starting" } })
	stop := r.watchJobs()
	r.finish("migrate", 1, false)
	r.await("migrate", "waits", func(run host.JobRunRecord) bool { return run.State == host.JobRunWaiting && run.WaitsFor != nil })
	stop()
	r.set(func(e *upEngine) { e.health = func(*upContainer) string { return "healthy" } })

	for _, retry := range []bool{false, true} {
		asked := r.jobRequest(host.Job, "migrate")
		asked.RetryJob = retry
		_, err := r.h.Plan(context.Background(), asked)
		refusedRunning(t, err)
	}
	r.vars["VERSION"] = "2"
	plan, err := r.plan()
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	r.engine.arm(0, "")
	res, err := r.apply(plan, 0, "")
	if err == nil || res.Outcome == host.OutcomeSucceeded || !strings.Contains(detailOf(err), "has a run that has not ended") {
		t.Fatal(res.Outcome, err, detailOf(err))
	}
	if changed := r.changes(); slices.ContainsFunc(changed, func(call string) bool { return strings.Contains(call, "/containers/") }) {
		t.Fatal(changed)
	}
}
