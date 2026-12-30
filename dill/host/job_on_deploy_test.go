//go:build linux || darwin

package host_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// report needs db, which has data to save and a bound file.
const onDeployRecipe = `amends "../dill.pkl"
engine = "docker"
volumes { ["data"] {}; ["copies"] {} }
jobs { ["report"] { image = "busybox"; command { "true" }; trigger = "manual"; dependsOn { "db" }; onDeploy = read("env:ON") } }
services {
  ["db"] { image = "busybox:" + read("env:VERSION"); healthcheck { test { "true" } }
    mounts { ["/data"] { volume = "data" }; ["/etc/app.conf"] { bind = "./app.conf" } }
    snapshot { image = "tool"; save { "dump" }; restore { "load" }; remove { "forget" }; keep { count = 3 }
      mounts { ["/data"] { volume = "data" }; ["/copies"] { volume = "copies" } } } }
}
`

// jobLogs is what a job writes, as its kept log has it.
const jobLogs = "working\ndone"

func onDeployRig(t *testing.T, onDeploy string) *upRig {
	t.Helper()
	r := newUpRig(t, onDeployRecipe, map[string]string{"app/app.conf": "one"})
	r.timeout = unhurried
	r.vars["ON"] = onDeploy
	r.set(func(e *upEngine) {
		e.health = func(*upContainer) string { return "healthy" }
		e.logs = jobLogs + "\n"
	})
	r.up()
	r.hangReport()
	return r
}

// applyStopping applies the plan of the request, agreeing to stop these runs.
func (r *upRig) applyStopping(request host.Request, plan host.Plan, stop ...string) (string, host.Result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), unhurried)
	defer cancel()
	id := newID()
	res, err := r.h.Apply(ctx, host.ApplyRequest{RequestID: id, Request: request, Digest: plan.Digest, StopRuns: stop}, nil)
	if ctx.Err() != nil {
		r.t.Error("Apply did not end by itself")
	}
	return id, res, err
}

// state is everything a declined request leaves as it was.
func (r *upRig) state() string {
	r.t.Helper()
	records, err := r.h.KeptJobs("app")
	if err != nil {
		r.t.Fatal(err)
	}
	file, err := os.ReadFile(r.delivered("app.conf"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		r.t.Fatal(err)
	}
	r.engine.mu.Lock()
	defer r.engine.mu.Unlock()
	for _, c := range r.engine.sorted() {
		records += "\n" + c.id + " " + c.name + " " + c.status + " " + c.startedAt
	}
	return records + "\n" + string(file)
}

// declined applies the request and holds that nothing changed by it.
func (r *upRig) declined(request host.Request, plan host.Plan, stop ...string) {
	r.t.Helper()
	before := r.state()
	r.engine.arm(0, "")
	_, res, err := r.applyStopping(request, plan, stop...)
	refusedRunning(r.t, err)
	if res.Outcome != host.OutcomeDeclined || !strings.Contains(detailOf(err), `job "report"`) {
		r.t.Fatal(res.Outcome, detailOf(err))
	}
	if changed := r.changes(); len(changed) != 0 {
		r.t.Fatal(changed)
	}
	if after := r.state(); after != before {
		r.t.Fatalf("changed:\n%s\n%s", before, after)
	}
}

// stoppedBy holds that the request ended the run, once and with its log.
func (r *upRig) stoppedBy(request string, replace bool) {
	r.t.Helper()
	runs, err := r.h.KeptRuns("app")
	if err != nil || len(runs["report"]) != 1 {
		r.t.Fatal(runs, err)
	}
	run := runs["report"][0]
	if run.State != host.JobRunStopped || run.StoppedByDeploy != request || run.StoppedBy != "" || run.ReplacementDue != replace {
		r.t.Fatalf("%+v", run)
	}
	if run.Log == host.JobLogUnavailable {
		return // the engine would not give it, when it was asked to
	}
	if log := r.logOf("report", run); log != jobLogs {
		r.t.Fatalf("log %q", log)
	}
}

func TestOnDeployAgainstEachRequest(t *testing.T) {
	t.Parallel()
	stack := func(action host.Action) func(*upRig) host.Request {
		return func(r *upRig) host.Request { return r.action(action) }
	}
	for name, tc := range map[string]struct {
		request       func(*upRig) host.Request
		free, replace bool // not in the way; a replacement is due
		gone          bool // the request forgets the stack's runs
	}{
		"up": {request: func(r *upRig) host.Request {
			r.vars["VERSION"] = "2"
			r.write("app/app.conf", "two")
			return r.request()
		}, replace: true},
		"start":    {request: stack(host.Start), free: true},
		"restart":  {request: stack(host.Restart), replace: true},
		"stop":     {request: stack(host.Stop)},
		"down":     {request: stack(host.Down)},
		"rm":       {request: stack(host.Remove)},
		"teardown": {request: stack(host.Teardown)},
		"save":     {request: func(r *upRig) host.Request { return r.saveRequest("db") }, replace: true},
	} {
		for _, onDeploy := range []host.JobOnDeploy{host.JobAsk, host.JobRestart, host.JobWait} {
			t.Run(name+"/"+string(onDeploy), func(t *testing.T) {
				t.Parallel()
				r := onDeployRig(t, string(onDeploy))
				if name == "rm" {
					// What rm takes away is already stopped.
					if _, res, err := r.applyStopping(r.action(host.Stop), r.planOf(r.action(host.Stop))); err != nil {
						t.Fatal(err, detailOf(err), res)
					}
					r.set(func(e *upEngine) { e.health = func(*upContainer) string { return "healthy" } })
				}
				id := r.startJobWithoutServices(name == "rm")
				request := tc.request(r)
				plan := r.planOf(request)
				if tc.free {
					if len(plan.Runs) != 0 {
						t.Fatalf("%+v", plan.Runs)
					}
				} else if len(plan.Runs) != 1 {
					t.Fatalf("%+v", plan.Runs)
				} else if run := plan.Runs[0]; run.Run != id || run.Job != "report" || run.Named != "report" ||
					run.State != host.JobRunRunning || run.OnDeploy != onDeploy || run.Unstarted || run.Started.IsZero() {
					t.Fatalf("%+v", run)
				}
				var stop []string
				if !tc.free && onDeploy != host.JobRestart {
					r.declined(request, plan)
					r.declined(request, plan, newID()) // another run agreed to
					stop = []string{id}
					if onDeploy == host.JobWait {
						r.declined(request, plan, stop...)
						return
					}
				}
				request2, res, err := r.applyStopping(request, plan, stop...)
				if err != nil || res.Outcome != host.OutcomeSucceeded {
					t.Fatal(res.Outcome, err, detailOf(err))
				}
				if tc.free {
					if run := r.latest("report"); run.State != host.JobRunRunning || run.StoppedByDeploy != "" || r.job("report").status != "running" {
						t.Fatalf("%+v", run)
					}
					return
				}
				if r.job("report").status == "running" {
					t.Fatal("its container still runs")
				}
				if r.latest("report").ID == "" {
					if name != "teardown" && name != "rm" && name != "down" {
						t.Fatal("the run is gone")
					}
					return
				}
				r.stoppedBy(request2, tc.replace)
			})
		}
	}
}

// startJobWithoutServices starts report; with stopped, db is started for it
// first, as job_start needs it.
func (r *upRig) startJobWithoutServices(stopped bool) string {
	r.t.Helper()
	if stopped {
		r.set(func(e *upEngine) { e.find("app_db").status = "running" })
	}
	id := r.startJob()
	return id
}

func TestStopRunsAreBounded(t *testing.T) {
	t.Parallel()
	r := onDeployRig(t, "ask")
	id := r.startJob()
	plan := r.planOf(r.action(host.Stop))
	many := make([]string, 101)
	for i := range many {
		many[i] = id
	}
	for _, stop := range [][]string{many, {"report"}, {""}, {id, "../x"}} {
		_, res, err := r.applyStopping(r.action(host.Stop), plan, stop...)
		refusedWith(t, err, host.ReasonInvalidRequest)
		if res.Outcome == host.OutcomeSucceeded || r.job("report").status != "running" {
			t.Fatal(res.Outcome)
		}
	}
	if _, res, err := r.applyStopping(r.action(host.Stop), plan, many[:100]...); err != nil {
		t.Fatal(err, detailOf(err), res)
	}
}

// Damaged records refuse a request: they are never taken for no run.
func TestDamagedRunRecordsRefuseAStop(t *testing.T) {
	t.Parallel()
	r := onDeployRig(t, "restart")
	r.startJob()
	request := r.action(host.Stop)
	plan := r.planOf(request)
	if err := r.h.WriteKeptJobs("app", []byte("damaged")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.Plan(context.Background(), request); err == nil {
		t.Fatal("planned")
	}
	if _, res, err := r.applyStopping(request, plan); err == nil || res.Outcome == host.OutcomeSucceeded {
		t.Fatal(res.Outcome, err)
	}
	if r.container("db").status != "running" || r.job("report").status != "running" {
		t.Fatal("stopped")
	}
}

// The engine that does not say what a run uses stops the request.
func TestAnEngineThatDoesNotSayWhatARunUses(t *testing.T) {
	t.Parallel()
	r := onDeployRig(t, "restart")
	r.startJob()
	request := r.action(host.Stop)
	plan := r.planOf(request)
	r.set(func(e *upEngine) {
		name := jobContainer("report")
		id := e.find(name).id
		e.breaks = func(method, path string) fault {
			if method == "GET" && (strings.Contains(path, id) || strings.Contains(path, name)) {
				return faultFail
			}
			return ""
		}
	})
	if _, err := r.h.Plan(context.Background(), request); err == nil {
		t.Fatal("planned")
	}
	if _, res, err := r.applyStopping(request, plan); err == nil || res.Outcome != host.OutcomeDeclined {
		t.Fatal(res.Outcome, err)
	}
	r.set(func(e *upEngine) { e.breaks = nil })
	if r.container("db").status != "running" || r.job("report").status != "running" {
		t.Fatal("stopped")
	}
}

// A container the engine does not stop fails the request before it changes
// anything else, and the run is still to be stopped.
func TestARunThatDoesNotStopFailsTheRequest(t *testing.T) {
	t.Parallel()
	r := onDeployRig(t, "restart")
	r.startJob()
	r.vars["VERSION"] = "2"
	r.write("app/app.conf", "two")
	request := r.request()
	plan := r.planOf(request)
	db, job := r.container("db"), r.job("report")
	r.set(func(e *upEngine) {
		e.refuse = func(_, path string) bool { return strings.HasSuffix(path, job.id+"/stop") }
	})
	id, res, err := r.applyStopping(request, plan)
	if err == nil || res.Outcome != host.OutcomeFailed || res.Reason != host.ReasonEngineError {
		t.Fatal(res.Outcome, res.Reason, err)
	}
	if now := r.container("db"); now.id != db.id || now.status != "running" {
		t.Fatalf("%+v", now)
	}
	if file, err := os.ReadFile(r.delivered("app.conf")); err != nil || string(file) != "one" {
		t.Fatal(string(file), err)
	}
	if run := r.latest("report"); run.State != host.JobRunRunning || run.StoppedByDeploy != id || !run.ReplacementDue {
		t.Fatalf("%+v", run)
	}
	// The watcher sees it through.
	r.set(func(e *upEngine) { e.refuse = nil })
	r.watchJobs()
	r.ran("report")
	r.stoppedBy(id, true)
	if r.latest("report").Log == host.JobLogUnavailable {
		t.Fatal("no log")
	}
}

// A stop asked for by a person comes first, and is theirs.
func TestTheFirstToAskStopsARun(t *testing.T) {
	t.Parallel()
	r := onDeployRig(t, "restart")
	r.startJob()
	job := r.job("report")
	r.set(func(e *upEngine) {
		e.refuse = func(_, path string) bool { return strings.HasSuffix(path, job.id+"/stop") }
	})
	if err := r.stopRun("report"); err == nil && r.latest("report").StoppedBy == "" {
		t.Fatal("not asked")
	}
	r.set(func(e *upEngine) { e.refuse = nil })
	if _, res, err := r.applyStopping(r.action(host.Stop), r.planOf(r.action(host.Stop))); err != nil {
		t.Fatal(err, detailOf(err), res)
	}
	if run := r.latest("report"); run.State != host.JobRunStopped || run.StoppedBy != "made-up person" || run.StoppedByDeploy != "" || run.ReplacementDue {
		t.Fatalf("%+v", run)
	}
}

// A run that ended by itself before it was told to stop is not stopped.
func TestARunThatEndsByItself(t *testing.T) {
	ends := func(t *testing.T, r *upRig, stop []string, request host.Request, plan host.Plan) {
		t.Helper()
		_, res, err := r.applyStopping(request, plan, stop...)
		host.SetApplyHook(nil)
		if err != nil || res.Outcome != host.OutcomeSucceeded {
			t.Fatal(res.Outcome, err, detailOf(err))
		}
		if run := r.latest("report"); run.State != host.JobRunSucceeded || run.StoppedByDeploy != "" || run.ReplacementDue || r.logOf("report", run) != jobLogs {
			t.Fatalf("%+v", run)
		}
	}
	// Not parallel: the hook is the process's.
	for _, point := range []string{"", "gated", "started"} {
		t.Run(point, func(t *testing.T) {
			r := onDeployRig(t, "ask")
			id := r.startJob()
			r.vars["VERSION"] = "2"
			request := r.request()
			plan := r.planOf(request)
			stop := []string{id}
			if point == "" {
				r.finish("report", 0, false)
				stop = nil
			} else {
				defer host.SetApplyHook(nil)
				host.SetApplyHook(func(at string) {
					if at == point {
						r.finish("report", 0, false)
					}
				})
			}
			ends(t, r, stop, request, plan)
		})
	}
}

// A pull can change what is recreated: the request is judged again by what is
// carried out.
func TestAPullThatPutsAServiceInTheWay(t *testing.T) {
	t.Parallel()
	recipe := strings.Replace(onDeployRecipe, `"busybox:" + read("env:VERSION")`, `"busybox:" + read("env:VERSION"); pullPolicy = "always"`, 1)
	r := newUpRig(t, recipe, map[string]string{"app/app.conf": "one"})
	r.timeout = unhurried
	r.vars["ON"] = "ask"
	r.set(func(e *upEngine) {
		e.health = func(*upContainer) string { return "healthy" }
		e.logs = jobLogs + "\n"
	})
	r.up()
	r.hangReport()
	id := r.startJob()
	plan := r.planOf(r.request())
	if len(plan.Runs) != 0 {
		t.Fatalf("%+v", plan.Runs)
	}
	r.set(func(e *upEngine) {
		e.tags = map[string]string{}
		e.pulls = func(image, _ string) string {
			if strings.HasSuffix(image, "busybox") {
				for _, ref := range []string{"busybox:1", "docker.io/library/busybox:1"} {
					e.tags[ref] = "sha256:" + strings.Repeat("7", 64)
				}
			}
			return ""
		}
	})
	db := r.container("db")
	r.engine.arm(0, "")
	_, res, err := r.applyStopping(r.request(), plan)
	refusedRunning(t, err)
	if res.Outcome != host.OutcomeDeclined {
		t.Fatal(res.Outcome)
	}
	if changed := r.changes(); slices.ContainsFunc(changed, func(call string) bool { return strings.Contains(call, "/containers/") }) {
		t.Fatal(changed)
	}
	if r.container("db").id != db.id || r.job("report").status != "running" {
		t.Fatal("changed")
	}
	plan = r.planOf(r.request())
	if _, res, err := r.applyStopping(r.request(), plan, id); err != nil {
		t.Fatal(err, detailOf(err), res)
	}
	if now := r.container("db"); now.id == db.id || now.imageID == db.imageID {
		t.Fatalf("%+v", now)
	}
	if run := r.latest("report"); run.State != host.JobRunStopped || !run.ReplacementDue {
		t.Fatalf("%+v", run)
	}
}

// A rolled back update leaves the replacement due, and the next start settles it
// once.
func TestJobStartSettlesADueReplacementOnce(t *testing.T) {
	t.Parallel()
	r := onDeployRig(t, "restart")
	first := r.startJob()
	r.set(func(e *upEngine) {
		e.health = func(c *upContainer) string {
			if c.image == "busybox:2" {
				return "unhealthy"
			}
			return "healthy"
		}
	})
	r.vars["VERSION"], r.rollback = "2", true
	request := r.request()
	id, res, err := r.applyStopping(request, r.planOf(request))
	if err == nil || res.Outcome != host.OutcomeFailed || r.container("db").image != "busybox:1" {
		t.Fatal(res.Outcome, err, detailOf(err), r.container("db").image)
	}
	r.stoppedBy(id, true)
	r.vars["VERSION"], r.rollback = "1", false

	runs := func() []host.JobRunRecord {
		t.Helper()
		all, err := r.h.KeptRuns("app")
		if err != nil {
			t.Fatal(err)
		}
		return all["report"]
	}
	second := r.startJob()
	if got := runs(); len(got) != 2 || got[0].ID != first || got[0].ReplacementDue || got[0].Replacement != second || got[1].ReplacementDue {
		t.Fatalf("%+v", got)
	}
	r.finish("report", 0, false)
	stop := r.watchJobs()
	r.ran("report")
	stop()
	r.startJob()
	if got := runs(); len(got) != 3 || got[0].Replacement != second || got[1].Replacement != "" || got[2].ReplacementDue {
		t.Fatalf("%+v", got)
	}
}

// A run whose replacement is due is kept, however many follow it.
func TestADueReplacementIsKept(t *testing.T) {
	t.Parallel()
	r := onDeployRig(t, "restart")
	first := r.startJob()
	request := r.action(host.Restart)
	if _, res, err := r.applyStopping(request, r.planOf(request)); err != nil {
		t.Fatal(err, detailOf(err), res)
	}
	records, err := r.h.KeptJobs("app")
	if err != nil {
		t.Fatal(err)
	}
	for range 30 {
		request, err := r.planJob(host.Job, "report")
		if err != nil {
			t.Fatal(err, detailOf(err))
		}
		r.set(func(e *upEngine) { e.hangs = nil })
		if res, err := r.applyJob(request); err != nil {
			t.Fatal(err, detailOf(err), res)
		}
	}
	runs, err := r.h.KeptRuns("app")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(runs["report"], func(run host.JobRunRecord) bool { return run.ID == first && run.ReplacementDue }) {
		t.Fatalf("%s\n%+v", records, runs["report"])
	}
}

// onDeploy is no part of what a job is: changing it runs and recreates nothing,
// and a manual job's success still counts.
func TestChangingOnlyOnDeploy(t *testing.T) {
	t.Parallel()
	// From the second version a service's hook asks for that success.
	recipe := strings.Replace(onDeployRecipe, "services {", `services {
  ["web"] { image = "busybox:" + read("env:VERSION"); restart = "no"
    when (read("env:VERSION") == "2") { hooks { beforeUp { ["report"] {} } } } }`, 1)
	r := newUpRig(t, recipe, map[string]string{"app/app.conf": "one"})
	r.timeout = unhurried
	r.vars["ON"] = "ask"
	r.set(func(e *upEngine) { e.health = func(*upContainer) string { return "healthy" } })
	r.up()
	manual, err := r.planJob(host.Job, "report")
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	if res, err := r.applyJob(manual); err != nil {
		t.Fatal(err, detailOf(err), res)
	}
	r.vars["ON"] = "wait"
	plan := r.planOf(r.request())
	for _, change := range plan.Changes {
		if change.Verb != host.VerbNone && change.Verb != host.VerbKeep {
			t.Fatalf("%+v", change)
		}
	}
	if len(plan.Hooks) != 0 {
		t.Fatalf("%+v", plan.Hooks)
	}
	r.vars["VERSION"] = "2"
	r.up()
}

// A move is refused while a run has not ended; secrets are not held back.
func TestWhatARunHoldsBesides(t *testing.T) {
	t.Parallel()
	r := onDeployRig(t, "wait")
	r.startJob()
	// Its job's container is all that is left of the stack.
	r.set(func(e *upEngine) { delete(e.containers, e.find("app_db").id) })
	_, err := r.h.MarkMove(context.Background(), host.MoveMark{Stack: "app", ID: newID(), Role: host.MoveSource})
	var failure *host.Error
	if !errors.As(err, &failure) || failure.Reason != host.ReasonMoveState || !strings.Contains(failure.Detail, jobContainer("report")) {
		t.Fatal(err, detailOf(err))
	}
	if r.latest("report").State != host.JobRunRunning || r.job("report").status != "running" {
		t.Fatal("changed")
	}
}
