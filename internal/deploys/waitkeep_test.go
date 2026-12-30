package deploys

import (
	"context"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

const (
	askJob  = agentapi.JobOnDeploy_JOB_ON_DEPLOY_ASK
	waitJob = agentapi.JobOnDeploy_JOB_ON_DEPLOY_WAIT
)

// stillWaits fails unless rec is the review that waits.
func (r *rig) stillWaits(t *testing.T, rec *hostdeploy.Record) {
	t.Helper()
	got, err := r.Requests.Store.Load(rec.StackID, rec.RequestID)
	if err != nil || got.Waits == nil || got.State != hostdeploy.StateReviewed {
		t.Fatalf("the waiting review is gone: %+v, %v", got, err)
	}
	st, err := r.stacks.Get(rec.StackID)
	testutil.OK(t, err)
	if w, err := r.Waiting(st); err != nil || w.Review == nil || w.Review.RequestID != rec.RequestID {
		t.Fatalf("%+v, %v", w, err)
	}
}

// Only a person's next review replaces one that waits. Whatever else plans the
// stack leaves it, whether it is held by the same job or goes through.
func TestOnlyAPageReviewReplacesAWaitingOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, other := range map[string]func(*testing.T, *rig){
		"a scheduled save": func(_ *testing.T, r *rig) { _, _ = r.SaveData(ctx, "web", nil) },
		"an API deploy":    func(_ *testing.T, r *rig) { _, _ = r.Up(ctx, "web", "api: ci", false, false) },
		"an API deploy that goes through": func(t *testing.T, r *rig) {
			r.ended()
			out, err := r.Up(ctx, "web", "api: ci", false, false)
			if err != nil || !out.Sent {
				t.Fatal(out.Sent, err)
			}
		},
		"a trigger":   func(_ *testing.T, r *rig) { _, _ = r.Unattended(ctx, "web", "webhook: ci", nil) },
		"a job start": func(_ *testing.T, r *rig) { _, _ = r.StartJob(ctx, "web", "owner", "seed") },
		"a keeper restart": func(_ *testing.T, r *rig) {
			_, _ = r.RunServices(ctx, "web", "brine", hostdeploy.ActionRestart, []string{"web"})
		},
		"a plan for a run or the API": func(t *testing.T, r *rig) {
			r.ended()
			_, err := r.PlanStep(ctx, "web", "api: ci", hostdeploy.ActionUp)
			testutil.OK(t, err)
		},
		"an update pulled for the API": func(t *testing.T, r *rig) {
			r.ended()
			r.host.RunsTwoImages(hosttest.NewImage())
			_, err := r.UpdatePull(ctx, "web", "api: ci", nil, false, false)
			testutil.OK(t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, _, _ := waitRig(t)
			r.deploy(t)
			all, err := r.Requests.Store.List("web")
			testutil.OK(t, err)
			r.host.Snapshots = []*agentapi.Snapshot{{SnapshotId: all[0].SnapshotID, Stack: "web", Digest: all[0].ArchiveDigest}}
			r.host.Steps = []*agentapi.PlannedSnapshot{{Service: "web", Action: "save"}}
			r.host.Existing = []*agentapi.Container{{Id: "web", Name: "web-web", Stack: "web", State: "running", Status: "Up 1 hour", Labels: map[string]string{"dill.stack": "web", "dill.service": "web"}}}
			rec := waits(t, r)
			plans := len(r.host.PlanReqs)
			other(t, r)
			if len(r.host.PlanReqs) == plans {
				t.Fatal("nothing was planned")
			}
			r.stillWaits(t, rec)
		})
	}
}

// An update a person reviews on the stack's page is their next review.
func TestAPageUpdateReviewReplacesAWaitingOne(t *testing.T) {
	t.Parallel()
	r, _, _ := waitRig(t)
	r.host.RunsTwoImages(hosttest.NewImage())
	r.deploy(t)
	waits(t, r)
	u, err := r.Discover(t.Context(), "web", "admin", nil)
	testutil.OK(t, err)
	rec, err := r.PlanUpdate(t.Context(), u, nil, nil)
	testutil.OK(t, err)
	if w := r.waits(t); w.Review != nil || w.Ended == nil || w.Ended.RequestID != rec.RequestID || w.Ended.WaitEnded != hostdeploy.WaitReplaced {
		t.Fatalf("%+v", w)
	}
}

// reviewAndGit has a person's review of the Git stack "g" waiting for reviewed,
// and then Git's commit waiting for polled.
func reviewAndGit(t *testing.T, reviewed, polled []*agentapi.PlannedRun) (*rig, *clock, *hostdeploy.Record) {
	t.Helper()
	r, at, _ := waitRig(t)
	push := r.gitRepo(t)
	push("amends \"y\"\n")
	r.has(reviewed, polled)
	st, err := r.stacks.Get("g")
	testutil.OK(t, err)
	r.host.PlanRuns = reviewed
	rec, err := r.Review(t.Context(), st, hostdeploy.PlanInput{Stack: "g", Actor: "admin", Action: hostdeploy.ActionUp}, nil)
	testutil.OK(t, err)
	rec, err = r.WaitForJobs(t.Context(), st, hostdeploy.ApplyInput{RequestID: rec.RequestID, Actor: "admin"}, false)
	testutil.OK(t, err)
	r.host.PlanRuns = polled
	out, err := r.AutoDeployGit(t.Context(), "g")
	if err != nil || out.Held == nil || r.host.Applies != 0 {
		t.Fatalf("%+v, %v", out, err)
	}
	return r, at, rec
}

// has has the host list these runs as under way, and its plans none.
func (r *rig) has(lists ...[]*agentapi.PlannedRun) {
	jobs := &agentapi.Jobs{Known: true}
	listed := map[string]bool{}
	for _, list := range lists {
		for _, run := range list {
			if !listed[run.Run] {
				listed[run.Run] = true
				jobs.Items = append(jobs.Items, &agentapi.JobStatus{Name: run.Job, OnDeploy: run.OnDeploy, Current: &agentapi.JobRun{Id: run.Run, Job: run.Job}})
			}
		}
	}
	r.host.Jobs, r.host.PlanRuns = jobs, nil
}

// next runs the loop's next look at the host.
func (r *rig) next(t *testing.T, at *clock) {
	t.Helper()
	at.later()
	r.pass(t.Context())
}

// One thing is sent at a time, and sending one leaves the other waiting.
func TestAGitDeployAndAReviewDoNotDropEachOther(t *testing.T) {
	one, two := planned(runOne, "backup", askJob), planned(runTwo, "report", askJob)
	t.Run("the automatic work goes first", func(t *testing.T) {
		r, at, rec := reviewAndGit(t, []*agentapi.PlannedRun{one, two}, []*agentapi.PlannedRun{one})
		r.stillWaits(t, rec)
		r.has([]*agentapi.PlannedRun{two})
		r.next(t, at)
		if w := r.held.all()["g"]; r.host.Applies != 1 || w.Deploy != nil {
			t.Fatalf("applies %d, %+v", r.host.Applies, w.Deploy)
		}
		r.stillWaits(t, rec)
		r.has()
		r.next(t, at)
		if got, err := r.Requests.Store.Load("g", rec.RequestID); err != nil || !got.Succeeded() {
			t.Fatalf("%+v, %v", got, err)
		}
	})
	t.Run("the review goes first", func(t *testing.T) {
		r, at, rec := reviewAndGit(t, []*agentapi.PlannedRun{one}, []*agentapi.PlannedRun{two})
		r.has([]*agentapi.PlannedRun{two})
		r.next(t, at)
		if got, err := r.Requests.Store.Load("g", rec.RequestID); err != nil || !got.Succeeded() || r.host.Applies != 1 {
			t.Fatalf("applies %d, %+v, %v", r.host.Applies, got, err)
		}
		if w := r.held.all()["g"]; w.Deploy == nil {
			t.Fatal("the review took the automatic work with it")
		}
		r.has()
		r.next(t, at)
		r.next(t, at)
		if w := r.held.all()["g"]; w.waits() {
			t.Fatalf("%+v", w)
		}
	})
}
