package hostdeploy_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

// sendJob applies a reviewed record and returns it as Dill answered it.
func sendJob(t *testing.T, svc *hostdeploy.Service, rec *hostdeploy.Record, actor string) *hostdeploy.Record {
	t.Helper()
	run, err := svc.Apply(t.Context(), hostdeploy.ApplyInput{Stack: rec.StackID, RequestID: rec.RequestID, Host: rec.Host, Actor: actor, Variables: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for from := 0; ; {
		p := run.Wait(ctx, from)
		if p.Done {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("the request did not finish")
		}
		from = p.Next
	}
	got, err := svc.Store.Load(rec.StackID, rec.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func planned(t *testing.T, svc *hostdeploy.Service, in hostdeploy.PlanInput) *hostdeploy.Record {
	t.Helper()
	rec, err := svc.Plan(t.Context(), in)
	if err != nil {
		if refused, ok := errors.AsType[*hostdeploy.Refused](err); ok {
			t.Fatalf("plan: %v: %s %v", err, refused.Refusal.GetDetail(), refused.Refusal.GetDiagnostics())
		}
		t.Fatal(err)
	}
	return rec
}

func runsOf(t *testing.T, svc *hostdeploy.Service, hostID, job string) []*agentapi.JobRun {
	t.Helper()
	client, err := svc.Dir.Client(hostID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.ListJobRuns(t.Context(), &agentapi.ListJobRunsRequest{Stack: "jobs", Job: job})
	if err != nil || got.GetRefusal() != nil {
		t.Fatal(got.GetRefusal(), err)
	}
	return got.GetRuns().GetItems()
}

// A start is over once the run is recorded: its outcome is not the job's, the
// run has the request's ID and says who asked, the stack is free, and the job
// cannot be started again while it runs.
func TestJobStart(t *testing.T) {
	t.Parallel()
	for name, paired := range map[string]bool{"local": false, "paired": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake, svc, hostID := jobRig(t, paired)
			fake.set("seed", stays)
			input := func(job string) hostdeploy.PlanInput {
				return hostdeploy.PlanInput{Stack: "jobs", Host: hostID, Actor: "owner", Entrypoint: "main.pkl", Variables: map[string]string{},
					Source: jobSource(t), Action: hostdeploy.ActionJobStart, Job: job}
			}
			rec := planned(t, svc, input("seed"))
			if !rec.NeedsSecondPerson() || rec.RunsDeployed() {
				t.Fatalf("current files are reviewed as a job is: %+v", rec)
			}
			got := sendJob(t, svc, rec, "owner")
			if got.Outcome != hostdeploy.OutcomeSucceeded || got.Unresolved() || got.Succeeded() {
				t.Fatalf("start: %s %s", got.Outcome, got.Reason)
			}
			if name, _ := got.Job(); name != "seed" {
				t.Fatalf("job %q", name)
			}
			runs := runsOf(t, svc, hostID, "seed")
			if len(runs) != 1 || runs[0].GetId() != got.RequestID || runs[0].GetActor() != "owner" || runs[0].GetCause() != agentapi.JobRunCause_JOB_RUN_CAUSE_PERSON {
				t.Fatalf("runs: %v", runs)
			}
			_, err := svc.Plan(t.Context(), input("seed"))
			if hostdeploy.ReasonOf(err) != host.ReasonJobRunning {
				t.Fatalf("second start: %v", err)
			}
			// The first start holds nothing, so another job starts.
			other := sendJob(t, svc, planned(t, svc, input("migrate")), "owner")
			if other.Outcome != hostdeploy.OutcomeSucceeded {
				t.Fatalf("beside it: %s %s", other.Outcome, other.Reason)
			}
			if strings.Join(fake.runs(), ",") != "seed" {
				t.Logf("started so far: %v", fake.runs())
			}
		})
	}
}

// Two reviews of the same job can both be open: only one of them starts it.
func TestJobStartTwiceReviewed(t *testing.T) {
	t.Parallel()
	fake, svc, hostID := jobRig(t, false)
	fake.set("seed", stays)
	in := hostdeploy.PlanInput{Stack: "jobs", Host: hostID, Actor: "owner", Entrypoint: "main.pkl", Variables: map[string]string{},
		Source: jobSource(t), Action: hostdeploy.ActionJobStart, Job: "seed", Transient: true}
	first := planned(t, svc, in)
	in.Transient = false
	second := planned(t, svc, in)
	if err := svc.Store.Save(first); err != nil {
		t.Fatal(err)
	}
	if got := sendJob(t, svc, first, "owner"); got.Outcome != hostdeploy.OutcomeSucceeded {
		t.Fatalf("first: %s %s", got.Outcome, got.Reason)
	}
	got := sendJob(t, svc, second, "owner")
	if got.Outcome != hostdeploy.OutcomeDeclined || got.Reason != host.ReasonJobRunning || got.Unresolved() {
		t.Fatalf("second: %s %s", got.Outcome, got.Reason)
	}
}

// As last deployed: the files the host kept, not the source now, and nothing of
// the source is read.
func TestJobStartAsDeployed(t *testing.T) {
	t.Parallel()
	fake, svc, hostID := jobRig(t, false)
	fake.set("", stays)
	fake.set("seed", stays)
	up := planned(t, svc, hostdeploy.PlanInput{Stack: "jobs", Host: hostID, Actor: "owner", Entrypoint: "main.pkl", Variables: map[string]string{}, Source: jobSource(t)})
	deployed := sendJob(t, svc, up, "owner")
	if deployed.Outcome != hostdeploy.OutcomeSucceeded {
		t.Fatalf("deploy: %s %s %v", deployed.Outcome, deployed.Reason, hostdeploy.ResultOf(deployed))
	}
	start := hostdeploy.PlanInput{Stack: "jobs", Host: hostID, Actor: "owner", Variables: map[string]string{},
		Action: hostdeploy.ActionJobStart, Job: "seed", Deployed: true}
	rec := planned(t, svc, start)
	if rec.Base != deployed.RequestID || rec.SnapshotID != deployed.SnapshotID || !rec.RunsDeployed() || rec.NeedsSecondPerson() || rec.TakeOver {
		t.Fatalf("review: %+v", rec)
	}
	got := sendJob(t, svc, rec, "owner")
	if got.Outcome != hostdeploy.OutcomeSucceeded {
		t.Fatalf("start: %s %s %v", got.Outcome, got.Reason, hostdeploy.ResultOf(got))
	}
	if runs := runsOf(t, svc, hostID, "seed"); len(runs) != 1 || runs[0].GetId() != got.RequestID {
		t.Fatalf("runs: %v", runs)
	}
	changed := start
	changed.Variables = map[string]string{"BRINE_VAR_A": "1"}
	if _, err := svc.Plan(t.Context(), changed); !errors.Is(err, hostdeploy.ErrSaveVariables) {
		t.Fatalf("other variables: %v", err)
	}
}

// Only a start takes the files of the last deploy.
func TestOnlyAJobStartRunsAsDeployed(t *testing.T) {
	t.Parallel()
	svc := hostdeploy.Bare(t, oneHost{}, hostdeploy.NewStore(t.TempDir()), nil)
	for _, action := range []hostdeploy.Action{hostdeploy.ActionUp, hostdeploy.ActionJob} {
		in := hostdeploy.PlanInput{Stack: "jobs", Host: hostdeploy.LocalHost, Action: action, Deployed: true}
		if hostdeploy.IsJob(action) {
			in.Job = "seed"
		}
		if _, err := svc.Plan(t.Context(), in); !errors.Is(err, hostdeploy.ErrJobName) {
			t.Fatalf("%s: %v", action, err)
		}
	}
}
