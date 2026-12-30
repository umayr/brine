//go:build linux || darwin

package host_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// %s are the jobs, and %s the database's image.
const listRecipe = `amends "../dill.pkl"
engine = "docker"
jobs { %s }
services {
  ["db"] { image = "%s"; healthcheck { test { "true" } } }
  ["web"] { image = "busybox" }
}
`

const (
	listReport = `["report"] { image = "busybox"; command { "true" }; trigger = "manual"; dependsOn { "db" } } `
	listBackup = `["backup"] { image = "busybox"; command { "true" }; timeout = 90.s; onDeploy = "wait" } `
	listSweep  = `["sweep"] { image = "busybox"; command { "true" }; trigger = "manual"; onDeploy = "restart" } `
)

func (r *upRig) recipe(jobs, image string) {
	r.t.Helper()
	r.write("app/main.pkl", fmt.Sprintf(listRecipe, jobs, image))
}

// listed is Jobs with each job as a line.
func (r *upRig) listed() (bool, []string) {
	r.t.Helper()
	list, err := r.h.Jobs(context.Background(), "app")
	if err != nil {
		r.t.Fatal(err, detailOf(err))
	}
	var out []string
	for _, job := range list.Jobs {
		line := fmt.Sprintf("%s %s %s", job.Name, job.OnDeploy, job.Timeout)
		if job.Manual {
			line += " manual"
		}
		if job.Removed {
			line += " removed"
		}
		if job.Current != nil {
			line += " current"
		}
		if job.Last != nil {
			line += " " + string(job.Last.State)
		}
		out = append(out, line)
	}
	return list.Known, out
}

func (r *upRig) jobsAre(known bool, want ...string) {
	r.t.Helper()
	if isKnown, got := r.listed(); isKnown != known || !slices.Equal(got, want) {
		r.t.Fatalf("known %v, jobs %q; want %v %q", isKnown, got, known, want)
	}
}

// noted is what the records say of the last up.
func (r *upRig) noted() (request string, at time.Time) {
	r.t.Helper()
	kept, err := r.h.ReadKeptJobs("app")
	if err != nil {
		r.t.Fatal(err)
	}
	var file struct {
		Deployed struct {
			Request string    `json:"request"`
			At      time.Time `json:"at"`
		} `json:"deployed"`
	}
	if err := json.Unmarshal([]byte(kept), &file); err != nil {
		r.t.Fatal(err)
	}
	return file.Deployed.Request, file.Deployed.At
}

// act plans and applies the request that change makes of an up.
func (r *upRig) act(change func(*host.Request)) (host.Result, error) {
	r.t.Helper()
	request := r.request()
	change(&request)
	if request.Action != host.Up {
		request.Recipe.ShipBinds, request.Timeout = false, 0
	}
	plan, err := r.h.Plan(context.Background(), request)
	if err != nil {
		r.t.Fatal("plan: ", err, detailOf(err))
	}
	return r.applyJob(host.ApplyRequest{RequestID: newID(), Request: request, Digest: plan.Digest})
}

func (r *upRig) mustAct(change func(*host.Request)) {
	r.t.Helper()
	if res, err := r.act(change); err != nil {
		r.t.Fatal(err, detailOf(err), res)
	}
}

func listRig(t *testing.T) *upRig {
	t.Helper()
	return startRig(t, fmt.Sprintf(listRecipe, listReport+listBackup, "busybox"))
}

func TestAnUpRecordsTheJobsOfItsRecipe(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, fmt.Sprintf(listRecipe, listReport+listBackup, "busybox"), nil)
	r.timeout = unhurried
	r.engine.health = func(*upContainer) string { return "healthy" }
	r.jobsAre(false)
	before := time.Now()
	res := r.up()
	r.jobsAre(true, "backup wait 1m30s", "report ask 0s manual")
	if request, at := r.noted(); request != res.RequestID || at.Before(before) || at.After(time.Now()) {
		t.Fatal(request, at)
	}

	// An up of one service has the whole recipe's jobs.
	r.recipe(listSweep, "busybox")
	res = r.mustUp(func(q *host.Request) { q.Services = []string{"web"} })
	r.jobsAre(true, "sweep restart 0s manual")
	if request, _ := r.noted(); request != res.RequestID {
		t.Fatal(request)
	}

	// A recipe without jobs is not one that was never deployed.
	r.recipe("", "busybox")
	r.up()
	r.jobsAre(true)
}

func (r *upRig) mustUp(change func(*host.Request)) host.Result {
	r.t.Helper()
	res, err := r.act(change)
	if err != nil {
		r.t.Fatal(err, detailOf(err), res)
	}
	return res
}

func TestAnUpThatDoesNotSucceedChangesNoJobs(t *testing.T) {
	t.Parallel()
	for name, rollback := range map[string]bool{"failed": false, "rolled back": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := listRig(t)
			was, _ := r.noted()
			r.recipe(listSweep, "busybox:2")
			r.rollback = rollback
			r.set(func(e *upEngine) {
				e.health = func(c *upContainer) string {
					if c.image == "busybox:2" {
						return "unhealthy"
					}
					return "healthy"
				}
			})
			res, err := r.act(func(*host.Request) {})
			if err == nil || res.Outcome != host.OutcomeFailed {
				t.Fatal(res.Outcome, err, detailOf(err))
			}
			if restored := resource(t, res, host.Container, "db").State == host.ResourceRestored; restored != rollback {
				t.Fatal(res.Resources)
			}
			r.jobsAre(true, "backup wait 1m30s", "report ask 0s manual")
			if now, _ := r.noted(); now != was {
				t.Fatal(now)
			}
		})
	}
}

func TestADraftRecordsNoJobs(t *testing.T) {
	t.Parallel()
	r := listRig(t)
	was, _ := r.noted()
	r.recipe(listSweep, "busybox")
	request := r.request()
	request.Draft, request.Recipe.ShipBinds = true, false
	if _, err := r.h.Plan(context.Background(), request); err != nil {
		t.Fatal(err, detailOf(err))
	}
	r.jobsAre(true, "backup wait 1m30s", "report ask 0s manual")
	if now, _ := r.noted(); now != was {
		t.Fatal(now)
	}
}

func TestWhatTakesTheStackAwayClearsItsJobs(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		action host.Action
		stop   bool // first
	}{
		"down":     {action: host.Down},
		"teardown": {action: host.Teardown},
		"rm":       {action: host.Remove, stop: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := listRig(t)
			r.startJob()
			r.watchJobs()
			r.finish("report", 0, false)
			r.ran("report")
			if tc.stop {
				r.mustAct(func(q *host.Request) { q.Action = host.Stop })
			}
			// Some of it leaves the jobs, apart from a teardown, which takes all.
			if tc.action != host.Teardown {
				r.mustAct(func(q *host.Request) { q.Action, q.Services = tc.action, []string{"web"} })
				r.jobsAre(true, "backup wait 1m30s", "report ask 0s manual succeeded")
			}
			r.mustAct(func(q *host.Request) { q.Action = tc.action })
			r.jobsAre(false)
			if run := r.onlyRun("report"); run.State != host.JobRunSucceeded {
				t.Fatalf("the run is gone: %+v", run)
			}
		})
	}
}

func TestAJobThatWasRemovedIsListedWhileItsRunGoesOn(t *testing.T) {
	t.Parallel()
	r := listRig(t)
	id := r.startJob()
	r.recipe(listBackup, "busybox")
	r.up()
	r.jobsAre(true, "backup wait 1m30s", "report ask 0s removed current")
	list, err := r.h.Jobs(context.Background(), "app")
	if err != nil {
		t.Fatal(err)
	}
	runs, err := r.h.JobRuns(context.Background(), "app", "report")
	if err != nil {
		t.Fatal(err)
	}
	// As JobRuns gives them.
	got, want := list.Jobs[1].Current, runs[0]
	if a, b := fmt.Sprintf("%+v", *got), fmt.Sprintf("%+v", want); got.ID != id || !strings.HasPrefix(a, "{ID:"+id) || a != b {
		t.Fatal(a, b)
	}
	r.watchJobs()
	r.finish("report", 0, false)
	r.ran("report")
	r.jobsAre(true, "backup wait 1m30s")
}

// Nothing says what a stack's jobs are after a down, and a run started then is
// still listed.
func TestARunOfAStackWithNoUpRecordedIsListed(t *testing.T) {
	t.Parallel()
	r := startRig(t, fmt.Sprintf(listRecipe, listSweep, "busybox"))
	r.mustAct(func(q *host.Request) { q.Action = host.Down })
	r.jobsAre(false)
	request, err := r.planJob(host.JobStart, "sweep")
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	if _, err := r.applyJob(request); err != nil {
		t.Fatal(err, detailOf(err))
	}
	r.jobsAre(false, "sweep restart 0s current")
}

// A record that cannot be written leaves the deployment as it is. It is not
// parallel: the hook is of every Apply.
func TestJobsThatCannotBeRecordedFailNoUp(t *testing.T) {
	r := listRig(t)
	host.SetApplyHook(func(point string) {
		if point == "shipped" {
			if err := r.h.WriteKeptJobs("app", []byte("not records")); err != nil {
				t.Error(err)
			}
		}
	})
	defer host.SetApplyHook(nil)
	r.recipe(listSweep, "busybox")
	r.up()
	if _, err := r.h.Jobs(context.Background(), "app"); err == nil {
		t.Fatal("damaged records were listed")
	}
	if kept, err := r.h.ReadKeptJobs("app"); err != nil || kept != "not records" {
		t.Fatal(kept, err)
	}
}

// jobsPlanned are the jobs an up of the recipe as it is now would change.
func (r *upRig) jobsPlanned() (out []string) {
	r.t.Helper()
	plan, err := r.h.Plan(context.Background(), r.request())
	if err != nil {
		r.t.Fatal(err, detailOf(err))
	}
	for _, j := range plan.Jobs {
		out = append(out, j.Job+" "+string(j.Change))
	}
	return out
}

func (r *upRig) plannedAre(when string, want ...string) {
	r.t.Helper()
	if got := r.jobsPlanned(); !slices.Equal(got, want) {
		r.t.Fatalf("%s: %q, want %q", when, got, want)
	}
}

func TestAPlanNamesTheJobsThatTheLastUpDidNotHave(t *testing.T) {
	t.Parallel()
	const manual = `["hello"] { image = "busybox"; command { "echo"; "%s" }; trigger = "manual"; environment { ["A"] = "%s" } } `
	r := newUpRig(t, fmt.Sprintf(listRecipe, "", "busybox"), nil)
	r.timeout = unhurried
	r.engine.health = func(*upContainer) string { return "healthy" }
	// Without a record, as an earlier release leaves it.
	r.plannedAre("no jobs and no record")
	r.up()
	r.plannedAre("no jobs")

	ids := func() (out []string) {
		for _, c := range r.engine.containers {
			out = append(out, c.name+" "+c.id)
		}
		slices.Sort(out)
		return out
	}
	before := ids()
	for _, step := range []struct{ jobs, want string }{
		{fmt.Sprintf(manual, "one", "x"), "hello added"},
		{fmt.Sprintf(manual, "two", "x"), "hello changed"},
		{fmt.Sprintf(manual, "two", "y"), "hello changed"},
		{strings.Replace(fmt.Sprintf(manual, "two", "y"), "trigger", `onDeploy = "wait"; trigger`, 1), "hello changed"},
		{"", "hello removed"},
	} {
		r.recipe(step.jobs, "busybox")
		r.plannedAre(step.jobs, step.want)
		r.up()
		r.plannedAre("deployed: " + step.jobs)
	}
	if after := ids(); !slices.Equal(before, after) {
		t.Fatalf("a change of jobs replaced containers: %q, then %q", before, after)
	}
	kept, err := r.h.ReadKeptJobs("app")
	if err != nil || strings.Contains(kept, "echo") {
		t.Fatal("the record holds what the recipe says", err)
	}
}

// A change of only a schedule is planned and noted, and replaces nothing.
func TestAScheduleIsPlannedAndListed(t *testing.T) {
	t.Parallel()
	const job = `["sweep"] { image = "busybox"; command { "true" }; trigger = "manual"%s } `
	r := startRig(t, fmt.Sprintf(listRecipe, fmt.Sprintf(job, ""), "busybox"))
	ids := func() (out []string) {
		for _, c := range r.engine.containers {
			out = append(out, c.name+" "+c.id)
		}
		slices.Sort(out)
		return out
	}
	before := ids()
	listed := func() host.JobSchedule {
		t.Helper()
		list, err := r.h.Jobs(context.Background(), "app")
		if err != nil || len(list.Jobs) != 1 {
			t.Fatal(list, err)
		}
		return list.Jobs[0].Schedule
	}
	if got := listed(); got != (host.JobSchedule{}) {
		t.Fatal(got)
	}
	for _, step := range []struct {
		schedule string
		want     host.JobSchedule
	}{
		{`; schedule { every = 30.min }`, host.JobSchedule{Every: 30 * time.Minute}},
		{`; schedule { every = 6.h; at = "02:15" }`, host.JobSchedule{Every: 6 * time.Hour, At: "02:15"}},
		{`; schedule { at = "07:40" }`, host.JobSchedule{At: "07:40"}},
		{`; schedule { at = "07:40"; day = "sunday" }`, host.JobSchedule{At: "07:40", Day: "sunday"}},
		{`; schedule { at = "07:40"; day = "sunday"; zone = "Europe/Berlin" }`, host.JobSchedule{At: "07:40", Day: "sunday", Zone: "Europe/Berlin"}},
		{"", host.JobSchedule{}},
	} {
		was := listed()
		r.recipe(fmt.Sprintf(job, step.schedule), "busybox")
		r.plannedAre(step.schedule, "sweep changed")
		if got := listed(); got != was {
			t.Fatal("a plan changed the schedule: ", got)
		}
		r.up()
		r.plannedAre("deployed: " + step.schedule)
		if got := listed(); got != step.want {
			t.Fatalf("%s: %+v", step.schedule, got)
		}
		kept, err := r.h.ReadKeptJobs("app")
		if err != nil || strings.Contains(kept, `"schedule"`) != (step.want != host.JobSchedule{}) {
			t.Fatal(kept, err)
		}
	}
	if after := ids(); !slices.Equal(before, after) {
		t.Fatalf("a change of schedule replaced containers: %q, then %q", before, after)
	}
}
