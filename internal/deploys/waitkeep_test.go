package deploys

import (
	"context"
	"errors"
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

// review is a plan a person asks for on the stack's page.
func (r *rig) review(t *testing.T, action hostdeploy.Action) *hostdeploy.Record {
	t.Helper()
	rec, err := r.Review(t.Context(), r.stack(t), hostdeploy.PlanInput{Stack: "web", Actor: "admin", Action: action}, nil)
	testutil.OK(t, err)
	return rec
}

// send is the person's press of the button under rec, to the end of its run.
func (r *rig) send(t *testing.T, rec *hostdeploy.Record, opts hostdeploy.SendOptions) error {
	t.Helper()
	run, _, err := r.Apply(t.Context(), r.stack(t), hostdeploy.ApplyInput{RequestID: rec.RequestID, Actor: "admin", SendOptions: opts}, false)
	if err != nil {
		return err
	}
	for from := 0; ; {
		p := run.Wait(t.Context(), from)
		if from = p.Next; p.Done {
			return nil
		}
	}
}

// replaced fails unless the wait of old ended because by took its place.
func (r *rig) replaced(t *testing.T, old, by *hostdeploy.Record) {
	t.Helper()
	if got := r.record(t, old.RequestID); got.Waits != nil || got.WaitEnded != hostdeploy.WaitReplaced {
		t.Fatalf("the replaced review: %+v, %q", got.Waits, got.WaitEnded)
	}
	if got := r.record(t, by.RequestID); got.ReplacedWait != "admin" {
		t.Fatalf("the new one does not say whose it replaced: %q", got.ReplacedWait)
	}
}

// A plan may be discarded, so whatever plans the stack leaves the review that
// waits, and what is sent by anything but a person's press on the page does too.
func TestNoPlanRemovesAWaitingReview(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, other := range map[string]func(*testing.T, *rig){
		"a review on the page, discarded": func(t *testing.T, r *rig) {
			r.Discard("web", r.review(t, hostdeploy.ActionUp).RequestID)
		},
		"two reviews on the page": func(t *testing.T, r *rig) {
			first, second := r.review(t, hostdeploy.ActionUp), r.review(t, hostdeploy.ActionStop)
			// One other review is open beside the waiting one.
			if _, err := r.Requests.Store.Load("web", first.RequestID); !errors.Is(err, hostdeploy.ErrNotFound) || second.ReplacedWait != "" {
				t.Fatal(err, second.ReplacedWait)
			}
		},
		"an update reviewed on the page": func(t *testing.T, r *rig) {
			r.ended()
			r.host.RunsTwoImages(hosttest.NewImage())
			u, err := r.Discover(t.Context(), "web", "admin", nil)
			testutil.OK(t, err)
			rec, err := r.PlanUpdate(t.Context(), u, nil, nil)
			testutil.OK(t, err)
			if rec.ReplacedWait != "" {
				t.Fatal("a plan says it replaced the wait")
			}
		},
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

func TestASendFromThePageReplacesAWaitingReview(t *testing.T) {
	t.Parallel()
	for _, action := range []hostdeploy.Action{hostdeploy.ActionUp, hostdeploy.ActionStop, hostdeploy.ActionRestart} {
		t.Run(string(action), func(t *testing.T) {
			t.Parallel()
			r, at, _ := waitRig(t)
			r.deploy(t)
			old := waits(t, r)
			// The job ended, and the loop has not looked yet.
			r.ended()
			rec := r.review(t, action)
			r.stillWaits(t, old)
			testutil.OK(t, r.send(t, rec, hostdeploy.SendOptions{}))
			r.replaced(t, old, rec)
			if w := r.waits(t); w.Any() || w.Ended == nil || w.Ended.RequestID != old.RequestID {
				t.Fatalf("%+v", w)
			}
			applies := r.host.Applies
			r.next(t, at)
			if r.host.Applies != applies {
				t.Fatal("the replaced review was sent too")
			}
		})
	}
}

func TestARefusedSendLeavesAWaitingReview(t *testing.T) {
	t.Parallel()
	failed := errors.New("no")
	for name, c := range map[string]struct {
		before func(t *testing.T, r *rig)
		opts   hostdeploy.SendOptions
	}{
		"a job holds it up": {},
		"a variable changed": {before: func(t *testing.T, r *rig) {
			r.ended()
			testutil.OK(t, r.dill.Variables.Set("web", "A", "2", false))
		}},
		"what runs before the send fails": {
			before: func(_ *testing.T, r *rig) { r.ended() },
			opts:   hostdeploy.SendOptions{BeforeSend: func() error { return failed }},
		},
		"the files cannot be written": {
			before: func(_ *testing.T, r *rig) { r.ended() },
			opts:   hostdeploy.SendOptions{WriteSource: func() error { return failed }},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, _, _ := waitRig(t)
			old := waits(t, r)
			rec := r.review(t, hostdeploy.ActionUp)
			if c.before != nil {
				c.before(t, r)
			}
			if err := r.send(t, rec, c.opts); err == nil || r.host.Applies != 0 {
				t.Fatal("sent", err)
			}
			r.stillWaits(t, old)
			if got := r.record(t, rec.RequestID); got.ReplacedWait != "" {
				t.Fatal("a refused send says it replaced the wait")
			}
		})
	}
}

func TestAnotherReviewSetToWaitReplacesAWaitingOne(t *testing.T) {
	t.Parallel()
	r, at, _ := waitRig(t)
	old := waits(t, r)
	rec := reviewAndWait(t, r)
	r.replaced(t, old, rec)
	r.stillWaits(t, rec)
	r.ended()
	r.next(t, at)
	if got := r.record(t, rec.RequestID); !got.Succeeded() || r.host.Applies != 1 {
		t.Fatalf("applies %d, %+v", r.host.Applies, got)
	}
}

// The loop may have read a review just before a person replaced it.
func TestTheLoopDoesNotSendAReplacedReview(t *testing.T) {
	t.Parallel()
	r, _, _ := waitRig(t)
	old := waits(t, r)
	r.ended()
	testutil.OK(t, r.send(t, r.review(t, hostdeploy.ActionUp), hostdeploy.SendOptions{}))
	if err := r.send(t, old, hostdeploy.SendOptions{Waited: true}); !errors.Is(err, hostdeploy.ErrNotReviewed) || r.host.Applies != 1 {
		t.Fatalf("applies %d, %v", r.host.Applies, err)
	}
}

func TestTheWaitingReviewIsSentWhileANewPlanIsOpen(t *testing.T) {
	t.Parallel()
	r, at, _ := waitRig(t)
	old := waits(t, r)
	rec := r.review(t, hostdeploy.ActionUp)
	r.ended()
	r.next(t, at)
	if got := r.record(t, old.RequestID); !got.Succeeded() || r.host.Applies != 1 {
		t.Fatalf("applies %d, %+v", r.host.Applies, got)
	}
	// The host refuses the plan made before that deploy.
	r.host.ApplyRefusal = &agentapi.Refusal{Reason: "stale_plan"}
	testutil.OK(t, r.send(t, rec, hostdeploy.SendOptions{}))
	if got := r.record(t, rec.RequestID); got.Outcome != hostdeploy.OutcomeDeclined || got.Reason != "stale_plan" || got.ReplacedWait != "" {
		t.Fatalf("%+v", got)
	}
	// What was sent was not replaced.
	if got := r.record(t, old.RequestID); got.WaitEnded != "" || !got.Succeeded() {
		t.Fatalf("%q, %+v", got.WaitEnded, got)
	}
}

// A review declined over a later run waits again, unless a person has sent
// another before the loop looked.
func TestASendReplacesAReviewThatIsAboutToWaitAgain(t *testing.T) {
	t.Parallel()
	r, at, _ := waitRig(t)
	old := waits(t, r)
	r.ended()
	r.host.ApplyRefusal = &agentapi.Refusal{Reason: "job_running"}
	r.host.OnApply = func() { r.running(runTwo, "report", waitJob) }
	r.pass(t.Context())
	if got := r.record(t, old.RequestID); got.JobsDeclined() == nil || got.Waits == nil {
		t.Fatalf("%+v", got)
	}
	r.host.ApplyRefusal, r.host.OnApply = nil, nil
	r.ended()
	rec := r.review(t, hostdeploy.ActionUp)
	testutil.OK(t, r.send(t, rec, hostdeploy.SendOptions{}))
	r.replaced(t, old, rec)
	r.next(t, at)
	r.next(t, at)
	if r.host.Applies != 2 || r.waits(t).Any() {
		t.Fatalf("applies %d", r.host.Applies)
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
