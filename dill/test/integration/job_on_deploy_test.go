//go:build integration

package integration

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// An update of a service that a running job needs waits for a person's word, and
// one of another service leaves the run alone.
func TestHostUpdateAgainstARunningJob(t *testing.T) {
	f := newApplyFixture(t)
	t.Cleanup(func() {
		// down keeps a job's container, which is on the stack's network.
		for _, id := range strings.Fields(runEngine(t, f.env, "ps", "-aq", "--filter", "label=dill.job-stack="+f.stack)) {
			runEngine(t, f.env, "rm", "-f", id)
		}
	})
	forever := `command { "sh"; "-c"; "trap 'exit 0' TERM; echo begun; while true; do sleep 1; done" }`
	service := func(variable string) string {
		return `image = "` + applyImage + `"; pullPolicy = "missing"; ` + forever + `; environment { ["K"] = read("env:` + variable + `") }`
	}
	f.recipeWith(`jobs { ["long"] { image = "`+applyImage+`"; `+forever+`; trigger = "manual"; dependsOn { "db" } } }`,
		map[string]string{"db": service("DB"), "aside": service("ASIDE")})
	variables := map[string]string{"DB": "1", "ASIDE": "1"}
	update := func() host.Request {
		request := f.request()
		request.Recipe.Variables = variables
		return request
	}
	// apply plans the request and applies it, agreeing to stop these runs.
	apply := func(request host.Request, stop ...string) (string, host.Result, error) {
		t.Helper()
		reviewed, id := f.plan(request), f.id()
		res, err := f.h.Apply(f.ctx, host.ApplyRequest{RequestID: id, Request: request, Digest: reviewed.Digest, StopRuns: stop}, nil)
		return id, res, err
	}
	must := func(request host.Request, stop ...string) string {
		t.Helper()
		id, res, err := apply(request, stop...)
		if err != nil || res.Outcome != host.OutcomeSucceeded {
			t.Fatal(err, failureDetail(err), res)
		}
		return id
	}
	service1 := func(name string) string {
		return strings.TrimSpace(runEngine(t, f.env, "ps", "-q", "--no-trunc", "--filter", "label=dill.stack="+f.stack, "--filter", "label=dill.service="+name))
	}
	newest := func() host.JobRunRecord {
		t.Helper()
		runs, err := f.h.JobRuns(f.ctx, f.stack, "long")
		if err != nil || len(runs) != 1 {
			t.Fatal(runs, err)
		}
		return runs[0]
	}
	must(update())

	start := f.request()
	start.Action, start.JobName, start.Timeout = host.JobStart, "long", 0
	start.Recipe.Variables = variables
	run := must(start)
	job := strings.TrimSpace(runEngine(t, f.env, "ps", "-q", "--no-trunc", "--filter", "label=dill.job-run="+run))
	for deadline := time.Now().Add(time.Minute); !strings.Contains(runEngine(t, f.env, "logs", job), "begun"); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("long never began")
		}
	}

	db, aside := service1("db"), service1("aside")
	variables["ASIDE"] = "2"
	if plan := f.plan(update()); len(plan.Runs) != 0 {
		t.Fatalf("%+v", plan.Runs)
	}
	must(update())
	if got := newest(); got.State != host.JobRunRunning || got.StoppedByDeploy != "" || service1("aside") == aside || service1("db") != db {
		t.Fatalf("%+v", got)
	}

	variables["DB"] = "2"
	if plan := f.plan(update()); len(plan.Runs) != 1 || plan.Runs[0].Run != run {
		t.Fatalf("%+v", plan.Runs)
	}
	_, res, err := apply(update())
	var failure *host.Error
	if !errors.As(err, &failure) || failure.Reason != host.ReasonJobRunning || res.Outcome != host.OutcomeDeclined {
		t.Fatal(res.Outcome, err, failureDetail(err))
	}
	if got := newest(); got.State != host.JobRunRunning || service1("db") != db {
		t.Fatalf("%+v", got)
	}

	id := must(update(), run)
	got := newest()
	if got.State != host.JobRunStopped || got.StoppedByDeploy != id || !got.ReplacementDue || got.Log != host.JobLogKept || service1("db") == db {
		t.Fatalf("%+v", got)
	}
	if text, _, err := f.h.JobLog(f.ctx, f.stack, "long", run); err != nil || text != "begun" {
		t.Fatalf("%q %v", text, err)
	}
}
