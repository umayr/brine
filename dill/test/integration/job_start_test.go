//go:build integration

package integration

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// A job that is started leaves its stack free: the call returns while it runs,
// and a service it has nothing to do with is deployed meanwhile.
func TestHostJobStartLeavesTheStackFree(t *testing.T) {
	f := newApplyFixture(t)
	t.Cleanup(func() {
		// down keeps a job's container, which is on the stack's network.
		for _, id := range strings.Fields(runEngine(t, f.env, "ps", "-aq", "--filter", "label=dill.job-stack="+f.stack)) {
			runEngine(t, f.env, "rm", "-f", id)
		}
	})
	f.recipeWith(`jobs { ["slow"] { image = "`+applyImage+`"; command { "sleep"; "20" }; dependsOn { "db" } } }`,
		map[string]string{"db": sleeper(""), "web": sleeper("")})
	up := f.request()
	up.Recipe.Variables = map[string]string{"VALUE": "one"}
	if res, err := f.apply(up, f.plan(up)); err != nil {
		t.Fatal(err, failureDetail(err), res)
	}

	start := f.request()
	start.Action, start.JobName, start.Timeout = host.JobStart, "slow", 0
	start.Recipe.Variables = up.Recipe.Variables
	reviewed := f.plan(start)
	id := f.id()
	began := time.Now()
	res, err := f.h.Apply(f.ctx, host.ApplyRequest{RequestID: id, Request: start, Digest: reviewed.Digest}, nil)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, failureDetail(err), res)
	}
	if took := time.Since(began); took >= 20*time.Second {
		t.Fatalf("the call waited %s for the job", took)
	}
	job := strings.TrimSpace(runEngine(t, f.env, "ps", "-q", "--no-trunc", "--filter", "label=dill.job-run="+id))
	runs, err := f.h.JobRuns(f.ctx, f.stack, "slow")
	if err != nil || len(runs) != 1 || runs[0].State != host.JobRunRunning || runs[0].Container != job || runs[0].Started.IsZero() {
		t.Fatalf("container %q, runs %+v, %v", job, runs, err)
	}

	change := f.request()
	change.Services = []string{"web"}
	change.Recipe.Variables = map[string]string{"VALUE": "two"}
	changed, err := f.apply(change, f.plan(change))
	if web := serviceResult(changed, "web"); err != nil || web == nil || web.Verb != host.VerbRecreate {
		t.Fatal(err, failureDetail(err), changed)
	}
	if running := runEngine(t, f.env, "ps", "-q", "--no-trunc", "--filter", "label=dill.job-run="+id); strings.TrimSpace(running) != job {
		t.Fatalf("the job did not run through the deploy: %q", running)
	}

	_, err = f.h.Plan(f.ctx, start)
	if failure, ok := errors.AsType[*host.Error](err); !ok || failure.Reason != host.ReasonJobRunning {
		t.Fatal("a second start:", err)
	}
}
