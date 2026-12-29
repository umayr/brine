//go:build linux || darwin

package host_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

const startRecipe = `amends "../dill.pkl"
engine = "docker"
jobs { ["report"] { image = "busybox"; command { "true" }; trigger = "manual"; dependsOn { "db" } } }
services { ["db"] { image = "busybox"; healthcheck { test { "true" } } } }
`

// report runs after migrate, which runs after prepare, which needs the database.
const startChainRecipe = `amends "../dill.pkl"
engine = "docker"
jobs {
  ["prepare"] { image = "busybox"; command { "true" }; dependsOn { "db" }; timeout = 90.s; successExitCodes { 3 } }
  ["migrate"] { image = "busybox"; command { "true" }; afterJobs { "prepare" }; environment { ["TOKEN"] = read("env:TOKEN") } }
  ["report"] { image = "busybox"; command { "true" }; trigger = "manual"; afterJobs { "migrate" } }
}
services { ["db"] { image = "busybox"; healthcheck { test { "true" } } } }
`

var startChain = []string{"prepare", "migrate", "report"}

const startToken = "made-up-token-5150"

// startRig is a stack that is up, whose job containers run until they are
// stopped.
func startRig(t *testing.T, recipe string) *upRig {
	t.Helper()
	r := newUpRig(t, recipe, nil)
	r.timeout = unhurried
	r.vars["TOKEN"] = startToken
	r.engine.health = func(*upContainer) string { return "healthy" }
	r.engine.hangs = func(c *upContainer) bool { return c.labels["dill.job-stack"] != "" }
	r.up()
	return r
}

func (r *upRig) jobRequest(action host.Action, job string) host.Request {
	request := r.request()
	request.Action, request.JobName, request.Timeout, request.Recipe.ShipBinds = action, job, 0, false
	return request
}

func (r *upRig) planJob(action host.Action, job string) (host.ApplyRequest, error) {
	request := r.jobRequest(action, job)
	plan, err := r.h.Plan(context.Background(), request)
	return host.ApplyRequest{RequestID: newID(), Request: request, Digest: plan.Digest}, err
}

func (r *upRig) applyJob(request host.ApplyRequest) (host.Result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := r.h.Apply(ctx, request, nil)
	if ctx.Err() != nil {
		r.t.Error("Apply did not end by itself")
	}
	return res, err
}

// startJob plans and applies job_start of report, which has to succeed.
func (r *upRig) startJob() string {
	r.t.Helper()
	request, err := r.planJob(host.JobStart, "report")
	if err != nil {
		r.t.Fatal("plan: ", err, detailOf(err))
	}
	res, err := r.applyJob(request)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		r.t.Fatal("apply: ", err, detailOf(err), res)
	}
	return request.RequestID
}

// onlyRun is the one run kept of the job, or a zero one when there is none.
func (r *upRig) onlyRun(job string) host.JobRunRecord {
	r.t.Helper()
	runs, err := r.h.JobRuns(context.Background(), "app", job)
	if err != nil || len(runs) > 1 {
		r.t.Fatalf("runs of %s: %+v %v", job, runs, err)
	}
	if len(runs) == 0 {
		return host.JobRunRecord{}
	}
	return runs[0]
}

func jobContainer(job string) string {
	return fmt.Sprintf("dill-job-%x", sha256.Sum256([]byte("app\x00"+job)))
}

// job is what the engine has under a job's name.
func (r *upRig) job(job string) upContainer {
	r.engine.mu.Lock()
	defer r.engine.mu.Unlock()
	if c := r.engine.find(jobContainer(job)); c != nil {
		return *c
	}
	return upContainer{}
}

func (r *upRig) set(change func(*upEngine)) {
	r.engine.mu.Lock()
	defer r.engine.mu.Unlock()
	change(r.engine)
}

// changes are the calls since arm(0, "") that change a container.
func (r *upRig) changes() []string {
	r.engine.mu.Lock()
	defer r.engine.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(r.engine.log), func(call string) bool {
		return !strings.HasPrefix(call, "DELETE ") && !strings.HasSuffix(call, "/create") && !strings.HasSuffix(call, "/start") && !strings.HasSuffix(call, "/stop")
	})
}

func afterID(request, job string) string {
	sum := sha256.Sum256([]byte(request + "\x00" + job))
	return hex.EncodeToString(sum[:])[:32]
}

func refusedRunning(t *testing.T, err error) {
	t.Helper()
	var failure *host.Error
	if !errors.As(err, &failure) || failure.Reason != host.ReasonJobRunning {
		t.Fatal("not refused as running: ", err, detailOf(err))
	}
}

func TestJobStartReturnsWhileTheJobRuns(t *testing.T) {
	t.Parallel()
	r := startRig(t, startRecipe)
	// Reviewed before the first run, and applied after it.
	second, err := r.planJob(host.JobStart, "report")
	if err != nil {
		t.Fatal(err)
	}
	id := r.startJob()
	run, container := r.onlyRun("report"), r.job("report")
	if run.ID != id || run.State != host.JobRunRunning || run.Cause != host.JobRunByPerson || run.Attempt != 1 || run.Attempts != 1 ||
		run.Container != container.id || run.Started.IsZero() || run.Asked.IsZero() || run.WaitsFor != nil || run.Deploy != id {
		t.Fatalf("%+v", run)
	}
	if container.status != "running" || container.labels["dill.job-run"] != id {
		t.Fatal(container.status, container.labels)
	}
	// The stack is free.
	r.up()

	r.engine.arm(0, "")
	res, err := r.applyJob(second)
	refusedRunning(t, err)
	if res.Outcome != host.OutcomeDeclined || len(r.changes()) > 0 {
		t.Fatal(res.Outcome, r.changes())
	}
	_, err = r.planJob(host.JobStart, "report")
	refusedRunning(t, err)
	if now := r.onlyRun("report"); now.ID != id {
		t.Fatalf("%+v", now)
	}
}

func TestJobStartRefusesARunningContainerNoRunNames(t *testing.T) {
	t.Parallel()
	r := startRig(t, startChainRecipe)
	request, err := r.planJob(host.JobStart, "report")
	if err != nil {
		t.Fatal(err)
	}
	// Of a job that runs before the named one, started by dill job.
	r.set(func(e *upEngine) {
		id := strings.Repeat("ab", 32)
		e.containers[id] = &upContainer{id: id, name: jobContainer("migrate"), status: "running",
			labels: map[string]string{"dill.job-stack": "app", "dill.job-name": "migrate"}}
	})
	r.engine.arm(0, "")
	_, err = r.applyJob(request)
	refusedRunning(t, err)
	if len(r.changes()) > 0 || r.onlyRun("prepare").ID != "" {
		t.Fatal(r.changes())
	}
}

func TestJobStartRecordsAChain(t *testing.T) {
	t.Parallel()
	r := startRig(t, startChainRecipe)
	id := r.startJob()
	want := []string{afterID(id, "prepare"), afterID(id, "migrate"), id}
	for i, job := range startChain {
		run, container := r.onlyRun(job), r.job(job)
		if run.ID != want[i] || run.Container != container.id || container.labels["dill.job-run"] != want[i] {
			t.Fatalf("%s: %+v %v", job, run, container.labels)
		}
		cause := host.JobRunAfterJob
		if job == "report" {
			cause = host.JobRunByPerson
		}
		if run.Cause != cause {
			t.Errorf("%s: %s", job, run.Cause)
		}
		if i == 0 {
			if run.State != host.JobRunRunning || run.WaitsFor != nil || container.starts != 1 {
				t.Fatalf("%+v", run)
			}
			continue
		}
		before := host.Resource{Kind: host.JobRun, Name: startChain[i-1]}
		if run.State != host.JobRunWaiting || run.WaitsFor == nil || *run.WaitsFor != before || run.Attempt != 0 || container.starts != 0 || container.status != "created" {
			t.Fatalf("%s: %+v %s", job, run, container.status)
		}
	}
	kept, err := r.h.KeptJobs("app")
	if err != nil || strings.Contains(kept, startToken) {
		t.Fatal("a value is in the records: ", err)
	}
	var file struct {
		Jobs map[string]struct{ Runs []map[string]any }
	}
	if err := json.Unmarshal([]byte(kept), &file); err != nil {
		t.Fatal(err)
	}
	first, last := file.Jobs["prepare"].Runs[0], file.Jobs["report"].Runs[0]
	got, _ := json.Marshal([]any{first["needs"], first["timeout"], first["successExitCodes"], first["next"], file.Jobs["migrate"].Runs[0]["next"], last["next"], last["needs"]})
	wantKept := fmt.Sprintf(`[[{"container":"app_db","healthCheck":true,"limit":245000000000,"service":"db"}],90000000000,[0,3],%q,%q,null,null]`, want[1], want[2])
	if string(got) != wantKept {
		t.Fatalf("got  %s\nwant %s", got, wantKept)
	}
}

func TestJobStartLooksAtTheServicesOnce(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		health string
		status string
		state  host.JobRunState
	}{
		"starting":  {health: "starting", state: host.JobRunWaiting},
		"stopped":   {health: "healthy", status: "exited", state: host.JobRunFailed},
		"unhealthy": {health: "unhealthy", state: host.JobRunFailed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := startRig(t, startChainRecipe)
			r.set(func(e *upEngine) {
				e.health = func(*upContainer) string { return tc.health }
				if tc.status != "" {
					e.find("app_db").status = tc.status
				}
			})
			r.startJob()
			db := host.Resource{Kind: host.Container, Name: "app_db", Service: "db"}
			first := r.onlyRun("prepare")
			if first.State != tc.state || !first.Started.IsZero() {
				t.Fatalf("%+v", first)
			}
			if tc.state == host.JobRunWaiting {
				if first.WaitsFor == nil || *first.WaitsFor != db || r.job("prepare").status != "created" || r.onlyRun("report").State != host.JobRunWaiting {
					t.Fatalf("%+v", first)
				}
				return
			}
			if first.Reason != host.ReasonUnhealthy || first.About == nil || *first.About != db || first.WaitsFor != nil || first.Detail == "" {
				t.Fatalf("%+v", first)
			}
			for _, job := range startChain[1:] {
				run := r.onlyRun(job)
				if run.State != host.JobRunFailed || run.Reason != host.ReasonJobFailed || run.WaitsFor != nil ||
					run.About == nil || *run.About != (host.Resource{Kind: host.JobRun, Name: "prepare"}) {
					t.Fatalf("%s: %+v", job, run)
				}
			}
			for _, job := range startChain {
				if c := r.job(job); c.id != "" {
					t.Errorf("the container of %s is left: %s", job, c.status)
				}
			}
			r.set(func(e *upEngine) {
				e.health = func(*upContainer) string { return "healthy" }
				e.find("app_db").status = "running"
			})
			// Nothing ran, so nothing asks for RetryJob.
			request, err := r.planJob(host.JobStart, "report")
			if err != nil {
				t.Fatal(err, detailOf(err))
			}
			if res, err := r.applyJob(request); err != nil {
				t.Fatal(err, detailOf(err), res)
			}
		})
	}
}

// What became of a start whose answer is lost is read from the container.
func TestJobStartSettlesAStartByTheContainer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		start  fault
		unread bool // the container cannot be read after it
		state  host.JobRunState
	}{
		"done, answer lost":     {start: faultLost, state: host.JobRunRunning},
		"never arrived":         {start: faultHang, state: host.JobRunWaiting},
		"refused":               {start: faultFail, state: host.JobRunFailed},
		"the engine cannot say": {start: faultLost, unread: true, state: host.JobRunWaiting},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := startRig(t, startChainRecipe)
			request, err := r.planJob(host.JobStart, "report")
			if err != nil {
				t.Fatal(err)
			}
			started := false
			r.set(func(e *upEngine) {
				e.breaks = func(method, path string) fault {
					if strings.HasSuffix(path, "/start") {
						started = true
						return tc.start
					}
					if tc.unread && started && strings.HasSuffix(path, "/json") && strings.Contains(path, "/containers/") {
						return faultFail
					}
					return ""
				}
			})
			res, err := r.applyJob(request)
			if err != nil || res.Outcome != host.OutcomeSucceeded {
				t.Fatal(err, detailOf(err), res)
			}
			r.set(func(e *upEngine) { e.breaks = nil })
			for _, item := range res.Resources {
				if item.State != host.ResourceDone {
					t.Errorf("%+v", item)
				}
			}
			run := r.onlyRun("prepare")
			if run.State != tc.state {
				t.Fatalf("%+v", run)
			}
			after := r.onlyRun("migrate")
			if tc.state == host.JobRunFailed {
				if run.Reason != host.ReasonEngineError || after.Reason != host.ReasonJobFailed || r.job("prepare").id != "" {
					t.Fatalf("%+v %+v", run, after)
				}
			} else if after.State != host.JobRunWaiting {
				t.Fatalf("%+v", after)
			}
		})
	}
}

func TestJobStartThatCannotPrepareLeavesNothing(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		create fault // of the second job's container
	}{
		"refused": {create: faultFail},
		"lost":    {create: faultLost},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := startRig(t, startChainRecipe)
			request, err := r.planJob(host.JobStart, "report")
			if err != nil {
				t.Fatal(err)
			}
			creates := 0
			r.set(func(e *upEngine) {
				e.breaks = func(_, path string) fault {
					if strings.HasSuffix(path, "/containers/create") {
						if creates++; creates == 2 {
							return tc.create
						}
					}
					return ""
				}
			})
			res, err := r.applyJob(request)
			// The reason dill job gives a create it cannot tell about, and not unknown.
			if err == nil || res.Outcome != host.OutcomeFailed || res.Reason != host.ReasonEngineUnavailable {
				t.Fatal(res.Outcome, res.Reason, err)
			}
			r.set(func(e *upEngine) { e.breaks = nil })
			for _, job := range startChain {
				if c := r.job(job); c.id != "" || r.onlyRun(job).ID != "" {
					t.Errorf("%s is left: %s", job, c.status)
				}
			}
			r.startJob()
		})
	}
}

// Apply that is cut off records nothing as running that was not, and never
// blocks its stack. The hook is one for all, so this test runs alone.
func TestJobStartCutOffBlocksNothing(t *testing.T) {
	defer host.SetApplyHook(nil)
	for _, point := range []string{"evaluated", "locked", "gated", "started", "prepared", "recorded", "finishing"} {
		t.Run(point, func(t *testing.T) {
			host.SetApplyHook(nil)
			r := startRig(t, startChainRecipe)
			request, err := r.planJob(host.JobStart, "report")
			if err != nil {
				t.Fatal(err)
			}
			reached := false
			host.SetApplyHook(func(at string) {
				if at == point {
					reached = true
					runtime.Goexit() // as the process ending does: the locks go, nothing more is written
				}
			})
			var over sync.WaitGroup
			over.Go(func() { r.h.Apply(context.Background(), request, nil) })
			over.Wait()
			host.SetApplyHook(nil)
			if !reached {
				t.Fatal("never reached")
			}
			res, err := r.h.Status(context.Background(), request.RequestID)
			want := host.OutcomeFailed
			if point == "evaluated" || point == "locked" || point == "gated" {
				want = host.OutcomeDeclined
			}
			if err != nil || res.Outcome != want || res.Reason != host.ReasonInterrupted {
				t.Fatal(res.Outcome, res.Reason, err)
			}
			r.up() // the stack is not blocked
			recorded := point == "recorded" || point == "finishing"
			if recorded != (r.onlyRun("prepare").ID != "") {
				t.Fatalf("%+v", r.onlyRun("prepare"))
			}
			if recorded {
				// Its runs are there to be looked after.
				_, err := r.planJob(host.JobStart, "report")
				refusedRunning(t, err)
				return
			}
			r.startJob()
		})
	}
}

// A container made for a run that was never recorded blocks neither dill job
// nor the hook of a deploy.
func TestAContainerWithoutARunBlocksNothing(t *testing.T) {
	const recipe = `amends "../dill.pkl"
engine = "docker"
jobs { ["migrate"] { image = "busybox"; command { "true" } } }
services { ["web"] { image = "busybox:" + read("env:VERSION"); hooks { beforeUp { ["migrate"] {} } } } }
`
	defer host.SetApplyHook(nil)
	for _, then := range []host.Action{host.Job, host.Up} {
		t.Run(string(then), func(t *testing.T) {
			r := newUpRig(t, recipe, nil)
			r.timeout = unhurried
			r.up()
			request, err := r.planJob(host.JobStart, "migrate")
			if err != nil {
				t.Fatal(err)
			}
			host.SetApplyHook(func(at string) {
				if at == "prepared" {
					runtime.Goexit()
				}
			})
			var over sync.WaitGroup
			over.Go(func() { r.h.Apply(context.Background(), request, nil) })
			over.Wait()
			host.SetApplyHook(nil)
			left := r.job("migrate")
			if left.status != "created" {
				t.Fatal(left.status)
			}
			if then == host.Up {
				r.vars["VERSION"] = "2"
				r.up()
			} else {
				request, err := r.planJob(host.Job, "migrate")
				if err != nil {
					t.Fatal(err, detailOf(err))
				}
				if res, err := r.applyJob(request); err != nil {
					t.Fatal(err, detailOf(err), res)
				}
			}
			if now := r.job("migrate"); now.id == left.id || now.starts != 1 {
				t.Fatal(now.status, now.starts)
			}
		})
	}
}

func TestJobStartWithEveryEngineCallFaulted(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("applies once for each engine call")
	}
	rig := func(t *testing.T) (*upRig, host.ApplyRequest) {
		r := startRig(t, startChainRecipe)
		request, err := r.planJob(host.JobStart, "report")
		if err != nil {
			t.Fatal(err)
		}
		return r, request
	}
	r, request := rig(t)
	r.engine.arm(0, "")
	if res, err := r.applyJob(request); err != nil {
		t.Fatal(err, detailOf(err), res)
	}
	r.engine.mu.Lock()
	calls := r.engine.calls
	r.engine.mu.Unlock()

	faulted := func(t *testing.T, at int, how fault) {
		r, request := rig(t)
		r.engine.arm(at, how)
		res, err := r.applyJob(request)
		r.engine.mu.Lock()
		r.engine.at = 0
		what := r.engine.faulted
		r.engine.mu.Unlock()
		say := fmt.Sprintf("after %q at %q (%s %s %v)", how, what, res.Outcome, res.Reason, detailOf(err))
		if res.Outcome == host.OutcomeUnknown {
			t.Fatal(say)
		}
		recorded := 0
		for _, job := range startChain {
			run, c := r.onlyRun(job), r.job(job)
			if run.ID != "" {
				recorded++
			}
			if c.starts > 0 && (run.ID == "" || c.labels["dill.job-run"] != run.ID || job != "prepare") {
				t.Fatalf("%s: %s ran, recorded as %+v", say, job, run)
			}
			if run.State == host.JobRunRunning && c.starts != 1 {
				t.Fatalf("%s: %s is recorded as running and was started %d times", say, job, c.starts)
			}
		}
		if (recorded == len(startChain)) != (res.Outcome == host.OutcomeSucceeded) || recorded != 0 && recorded != len(startChain) {
			t.Fatalf("%s: %d runs recorded", say, recorded)
		}
		r.up() // the stack is not blocked
		again, err := r.planJob(host.JobStart, "report")
		if recorded > 0 && !r.onlyRun("report").State.Ended() {
			refusedRunning(t, err)
			return
		}
		if err != nil {
			t.Fatal(say, ": a new start: ", err, detailOf(err))
		}
		if res, err := r.applyJob(again); err != nil {
			t.Fatal(say, ": a new start: ", err, detailOf(err), res)
		}
	}
	// A faulted apply mostly waits, so more run at once than -parallel allows.
	slots := make(chan struct{}, 16)
	var running sync.WaitGroup
	defer running.Wait()
	for _, how := range []fault{faultFail, faultHang, faultLost} {
		for at := 1; at <= calls; at++ {
			slots <- struct{}{}
			running.Go(func() {
				defer func() { <-slots }()
				t.Run(fmt.Sprintf("%s/%d", how, at), func(t *testing.T) { faulted(t, at, how) })
			})
		}
	}
}
