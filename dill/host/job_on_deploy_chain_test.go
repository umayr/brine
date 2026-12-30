//go:build linux || darwin

package host_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// report runs after migrate, which alone needs db, after prepare.
const onDeployChainRecipe = `amends "../dill.pkl"
engine = "docker"
jobs {
  ["prepare"] { image = "busybox"; command { "true" }; onDeploy = "restart" }
  ["migrate"] { image = "busybox"; command { "true" }; afterJobs { "prepare" }; dependsOn { "db" }; onDeploy = "%s" }
  ["report"] { image = "busybox"; command { "true" }; trigger = "manual"; afterJobs { "migrate" }; onDeploy = "restart" }
}
services { ["db"] { image = "busybox:" + read("env:VERSION"); healthcheck { test { "true" } } } }
`

// A chain is in the way when one that follows is, and counts as the strictest of
// its runs does.
func TestAChainInTheWayOfAnUpdate(t *testing.T) {
	t.Parallel()
	for _, onDeploy := range []host.JobOnDeploy{host.JobRestart, host.JobAsk, host.JobWait} {
		t.Run(string(onDeploy), func(t *testing.T) {
			t.Parallel()
			r := startRig(t, fmt.Sprintf(onDeployChainRecipe, onDeploy))
			r.set(func(e *upEngine) { e.logs = jobLogs + "\n" })
			r.startJob()
			head := r.latest("prepare").ID // the current run, not the one asked for
			r.vars["VERSION"] = "2"
			request := r.request()
			plan := r.planOf(request)
			if len(plan.Runs) != 1 {
				t.Fatalf("%+v", plan.Runs)
			}
			if run := plan.Runs[0]; run.Run != head || run.Job != "prepare" || run.Named != "report" || run.Unstarted ||
				run.OnDeploy != onDeploy || !slices.Equal(about(run), []string{"container db"}) {
				t.Fatalf("%+v", run)
			}
			var stop []string
			if onDeploy != host.JobRestart {
				// Only the current run's ID agrees to stop it.
				r.declinedChain(request, plan, r.latest("migrate").ID)
				stop = []string{head}
				if onDeploy == host.JobWait {
					r.declinedChain(request, plan, stop...)
					return
				}
			}
			id, res, err := r.applyStopping(request, plan, stop...)
			if err != nil {
				t.Fatal(err, detailOf(err), res)
			}
			if run := r.latest("prepare"); run.State != host.JobRunStopped || run.StoppedByDeploy != id || run.ReplacementDue {
				t.Fatalf("%+v", run)
			}
			for _, job := range []string{"migrate", "report"} {
				if run := r.latest(job); !run.State.Ended() || run.Attempt != 0 || run.ReplacementDue != (job == "report") {
					t.Fatalf("%s: %+v", job, run)
				}
			}
			if r.job("migrate").starts != 0 || r.job("prepare").status == "running" {
				t.Fatal("ran on")
			}
		})
	}
}

// Once its first run has ended, a chain has work to lose, though the one that is
// next has not started.
func TestAChainThatHasBegunIsNotUnstarted(t *testing.T) {
	t.Parallel()
	r := startRig(t, fmt.Sprintf(onDeployChainRecipe, host.JobAsk))
	r.startJob()
	r.vars["VERSION"] = "2"
	request := r.request()
	plan := r.planOf(request)
	r.finish("prepare", 0, false)
	_, _, err := r.applyStopping(request, plan)
	refusedRunning(t, err)
	if first, next := r.latest("prepare"), r.latest("migrate"); first.State != host.JobRunSucceeded || next.State != host.JobRunWaiting {
		t.Fatalf("%+v %+v", first, next)
	}
	plan = r.planOf(request)
	if len(plan.Runs) != 1 || plan.Runs[0].Job != "migrate" || plan.Runs[0].Unstarted {
		t.Fatalf("%+v", plan.Runs)
	}
	if _, res, err := r.applyStopping(request, plan, plan.Runs[0].Run); err != nil {
		t.Fatal(err, detailOf(err), res)
	}
	if run := r.latest("report"); run.State != host.JobRunStopped || !run.ReplacementDue {
		t.Fatalf("%+v", run)
	}
}

func (r *upRig) declinedChain(request host.Request, plan host.Plan, stop ...string) {
	r.t.Helper()
	before := r.state()
	_, res, err := r.applyStopping(request, plan, stop...)
	refusedRunning(r.t, err)
	if res.Outcome != host.OutcomeDeclined || r.state() != before {
		r.t.Fatal(res.Outcome, detailOf(err))
	}
}

// A chain none of whose runs has started is stopped without a word, however it
// is set.
func TestARunThatHasNotStartedIsStoppedUnasked(t *testing.T) {
	t.Parallel()
	for _, onDeploy := range []string{"ask", "wait"} {
		t.Run(onDeploy, func(t *testing.T) {
			t.Parallel()
			r := onDeployRig(t, onDeploy)
			r.set(func(e *upEngine) { e.health = func(*upContainer) string { return "starting" } })
			r.startJob()
			r.set(func(e *upEngine) { e.health = func(*upContainer) string { return "healthy" } })
			r.vars["VERSION"] = "2"
			request := r.request()
			plan := r.planOf(request)
			if len(plan.Runs) != 1 || !plan.Runs[0].Unstarted || plan.Runs[0].State != host.JobRunWaiting {
				t.Fatalf("%+v", plan.Runs)
			}
			id, res, err := r.applyStopping(request, plan)
			if err != nil {
				t.Fatal(err, detailOf(err), res)
			}
			if run := r.latest("report"); run.State != host.JobRunStopped || run.StoppedByDeploy != id || !run.ReplacementDue || run.Log != host.JobLogNone {
				t.Fatalf("%+v", run)
			}
			if r.job("report").starts != 0 {
				t.Fatal("started")
			}
		})
	}
}

// A down removes a job's container, though the job needs none of the services. A
// stop does not.
func TestADownTakesARunWithItsContainer(t *testing.T) {
	t.Parallel()
	r := startRig(t, `amends "../dill.pkl"
engine = "docker"
jobs { ["report"] { image = "busybox"; command { "true" }; trigger = "manual"; onDeploy = "wait" } }
services { ["db"] { image = "busybox" } }
`)
	r.startJob()
	if plan := r.planOf(r.action(host.Stop)); len(plan.Runs) != 0 {
		t.Fatalf("%+v", plan.Runs)
	}
	request := r.action(host.Down)
	plan := r.planOf(request)
	if len(plan.Runs) != 1 || !slices.Equal(about(plan.Runs[0]), []string{"container " + jobContainer("report")}) {
		t.Fatalf("%+v", plan.Runs)
	}
	r.declinedChain(request, plan)
}
