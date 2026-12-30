package deploys

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

const (
	runOne = "11111111111111111111111111111111"
	runTwo = "22222222222222222222222222222222"
)

// standing is a person whose right to deploy a test can take away.
type standing struct{ lost bool }

func (s *standing) Grant(context.Context) (auth.Grant, bool) {
	return auth.Grant{Method: "cookie", User: "admin"}, true
}

func (s *standing) Resume(ctx context.Context, _ auth.Grant) (context.Context, bool) {
	return ctx, !s.lost
}

// clock stands in for the loop's.
type clock struct{ at time.Time }

func (c *clock) now() time.Time { return c.at }
func (c *clock) later()         { c.at = c.at.Add(askEvery) }
func (r *rig) clock(at *clock)  { r.waiter.now = at.now }
func (r *rig) pass(ctx context.Context) time.Time {
	next := r.waitPass(ctx)
	r.waiter.going.Wait()
	return next
}

func planned(id, job string, onDeploy agentapi.JobOnDeploy) *agentapi.PlannedRun {
	return &agentapi.PlannedRun{Run: id, Job: job, Named: job, OnDeploy: onDeploy, State: agentapi.JobRunState_JOB_RUN_STATE_RUNNING}
}

// running has the host's plans and its list of jobs say that the job runs.
func (r *rig) running(id, job string, onDeploy agentapi.JobOnDeploy) {
	r.host.PlanRuns = []*agentapi.PlannedRun{planned(id, job, onDeploy)}
	r.host.Jobs = &agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{{Name: job, OnDeploy: onDeploy, Current: &agentapi.JobRun{Id: id, Job: job}}}}
}

// ended has the job's run over, as the list of jobs says it.
func (r *rig) ended() {
	r.host.Jobs = &agentapi.Jobs{Known: true}
	r.host.PlanRuns = nil
}

func (r *rig) up(ctx context.Context) (hostdeploy.AutomateResult, error) {
	return r.Run(ctx, "web", "admin", hostdeploy.ActionUp, "", nil)
}

func TestARunHoldsADeployByItsOnDeploy(t *testing.T) {
	t.Parallel()
	const ask, wait, restart = agentapi.JobOnDeploy_JOB_ON_DEPLOY_ASK, agentapi.JobOnDeploy_JOB_ON_DEPLOY_WAIT, agentapi.JobOnDeploy_JOB_ON_DEPLOY_RESTART
	for name, c := range map[string]struct {
		onDeploy  agentapi.JobOnDeploy
		stop      []string
		unstarted bool
		over      bool // the plan lists a run that has ended since
		sent      bool
		gone      bool
	}{
		"restart":                 {onDeploy: restart, sent: true},
		"restart with consent":    {onDeploy: restart, stop: []string{runOne}, sent: true},
		"ask":                     {onDeploy: ask},
		"ask with consent":        {onDeploy: ask, stop: []string{runOne}, sent: true},
		"wait":                    {onDeploy: wait},
		"wait with consent":       {onDeploy: wait, stop: []string{runOne}},
		"not started":             {onDeploy: wait, unstarted: true, sent: true},
		"ended since the plan":    {onDeploy: wait, over: true, sent: true},
		"an ID the plan lacks":    {onDeploy: ask, stop: []string{runOne, runTwo}, gone: true},
		"an ID and no run at all": {onDeploy: restart, stop: []string{runTwo}, gone: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.running(runOne, "backup", c.onDeploy)
			r.host.PlanRuns[0].Unstarted = c.unstarted
			if c.over {
				r.host.Jobs = &agentapi.Jobs{Known: true}
			}
			out, err := r.up(hostdeploy.AgreedToStop(t.Context(), c.stop))
			if c.sent {
				if err != nil || !out.Sent || !slices.Equal(r.host.Applied.GetStopRuns(), c.stop) {
					t.Fatalf("sent %v with %v, %v", out.Sent, r.host.Applied.GetStopRuns(), err)
				}
				return
			}
			held := hostdeploy.HeldBy(out, err)
			if held == nil || out.Sent || r.host.Applies != 0 || held.Gone != c.gone {
				t.Fatalf("not refused before sending: %+v, %v", out, err)
			}
			if hostdeploy.ReasonOf(err) != "job_running" || hostdeploy.WordOf(err, false) != "job_running" || r.Reason(err) != "job_running" {
				t.Errorf("reason %q, word %q, told %q", hostdeploy.ReasonOf(err), hostdeploy.WordOf(err, false), r.Reason(err))
			}
			if !c.gone && (err.Error() != "Job backup is running. Try again once its run has ended." || held.Runs[0].CanStop() != (c.onDeploy == ask)) {
				t.Errorf("%q, %+v", err, held.Runs)
			}
		})
	}
}

func TestADeclineOverALaterRunNamesTheJob(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.host.ApplyRefusal = &agentapi.Refusal{Reason: "job_running"}
	r.host.OnApply = func() { r.running(runOne, "backup", agentapi.JobOnDeploy_JOB_ON_DEPLOY_ASK) }
	out, err := r.up(t.Context())
	held := hostdeploy.HeldBy(out, err)
	if err != nil || held == nil || held.Error() != "Job backup is running. Try again once its run has ended." || !held.Runs[0].CanStop() {
		t.Fatalf("%+v, %v", held, err)
	}
}

// waits is a reviewed deploy that a person chose to wait with.
func waits(t *testing.T, r *rig) *hostdeploy.Record {
	t.Helper()
	r.running(runOne, "backup", agentapi.JobOnDeploy_JOB_ON_DEPLOY_WAIT)
	return reviewAndWait(t, r)
}

// reviewAndWait is waits once the host has the run.
func reviewAndWait(t *testing.T, r *rig) *hostdeploy.Record {
	t.Helper()
	rec, err := r.Review(t.Context(), r.stack(t), hostdeploy.PlanInput{Stack: "web", Actor: "admin", Action: hostdeploy.ActionUp}, nil)
	testutil.OK(t, err)
	marked, err := r.WaitForJobs(t.Context(), r.stack(t), hostdeploy.ApplyInput{RequestID: rec.RequestID, Actor: "admin"}, false)
	testutil.OK(t, err)
	return marked
}

func (r *rig) record(t *testing.T, id string) *hostdeploy.Record {
	t.Helper()
	rec, err := r.Requests.Store.Load("web", id)
	testutil.OK(t, err)
	return rec
}

func (r *rig) waits(t *testing.T) Waiting {
	t.Helper()
	w, err := r.Waiting(r.stack(t))
	testutil.OK(t, err)
	return w
}

func waitRig(t *testing.T) (*rig, *clock, *standing) {
	t.Helper()
	who, at := &standing{}, &clock{at: time.Now()}
	file := filepath.Join(t.TempDir(), "waits.json")
	r := newRig(t, func(d *Deps) {
		d.Standing, d.WaitFile = who, file
		vars, err := configvars.New(t.TempDir(), d.Stacks)
		testutil.OK(t, err)
		d.Dill.Variables = vars
	})
	r.clock(at)
	return r, at, who
}

func TestAWaitAppliesThePlanOnceTheRunEnds(t *testing.T) {
	t.Parallel()
	r, at, _ := waitRig(t)
	rec := waits(t, r)
	if w := r.waits(t).Review; w == nil || w.Waits.Runs[0].Job != "backup" {
		t.Fatalf("%+v", w)
	}
	// It does not age.
	if rec.Expired(at.at.Add(30 * 24 * time.Hour)) {
		t.Error("a waiting review expired")
	}
	r.pass(t.Context())
	if r.host.Applies != 0 {
		t.Fatal("applied while the job ran")
	}
	r.ended()
	// The host is asked again only after a while.
	calls := r.host.JobCalls.Load()
	r.pass(t.Context())
	if r.host.JobCalls.Load() != calls {
		t.Fatal("asked again at once")
	}
	at.later()
	r.pass(t.Context())
	r.pass(t.Context())
	if got := r.record(t, rec.RequestID); r.host.Applies != 1 || !got.Succeeded() || got.Waits != nil {
		t.Fatalf("applies %d, %+v", r.host.Applies, got)
	}
	calls = r.host.JobCalls.Load()
	at.later()
	if next := r.pass(t.Context()); !next.IsZero() || r.host.JobCalls.Load() != calls {
		t.Errorf("still waiting at %v", next)
	}
}

func TestAWaitSurvivesARestart(t *testing.T) {
	t.Parallel()
	r, at, _ := waitRig(t)
	rec := waits(t, r)
	s, err := New(r.deps)
	testutil.OK(t, err)
	r.Service = s
	r.clock(at)
	r.ended()
	r.pass(t.Context())
	if got := r.record(t, rec.RequestID); !got.Succeeded() {
		t.Fatalf("%+v", got)
	}
}

func TestAWaitEnds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		do     func(t *testing.T, r *rig, who *standing)
		reason string
	}{
		"cancelled": {func(t *testing.T, r *rig, _ *standing) {
			testutil.OK(t, r.CancelWait(t.Context(), r.stack(t), "admin"))
		}, hostdeploy.WaitCancelled},
		"the person may no longer deploy": {func(_ *testing.T, _ *rig, who *standing) { who.lost = true }, hostdeploy.WaitNotAsked},
		"a variable changed": {func(t *testing.T, r *rig, _ *standing) {
			testutil.OK(t, r.dill.Variables.Set("web", "A", "2", false))
		}, "variables_changed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, _, who := waitRig(t)
			rec := waits(t, r)
			c.do(t, r, who)
			r.ended()
			r.pass(t.Context())
			got := r.record(t, rec.RequestID)
			if r.host.Applies != 0 || got.Waits != nil || got.WaitEnded != c.reason {
				t.Fatalf("applies %d, reason %q", r.host.Applies, got.WaitEnded)
			}
			if w := r.waits(t); w.Any() || w.Ended == nil || w.Ended.WaitEnded != c.reason {
				t.Errorf("%+v", w)
			}
		})
	}
}

func TestANewReviewReplacesAWaitingOne(t *testing.T) {
	t.Parallel()
	r, _, _ := waitRig(t)
	waits(t, r)
	rec, err := r.Review(t.Context(), r.stack(t), hostdeploy.PlanInput{Stack: "web", Actor: "admin", Action: hostdeploy.ActionUp}, nil)
	testutil.OK(t, err)
	if w := r.waits(t); w.Any() || w.Ended == nil || w.Ended.RequestID != rec.RequestID || w.Ended.WaitEnded != hostdeploy.WaitReplaced {
		t.Fatalf("%+v", w)
	}
	r.ended()
	if next := r.pass(t.Context()); !next.IsZero() || r.host.Applies != 0 {
		t.Errorf("the replaced review waits on: %v, %d applies", next, r.host.Applies)
	}
}

func TestAWaitGoesOnOverALaterRun(t *testing.T) {
	t.Parallel()
	r, at, _ := waitRig(t)
	rec := waits(t, r)
	r.ended()
	r.host.ApplyRefusal = &agentapi.Refusal{Reason: "job_running"}
	r.host.OnApply = func() { r.running(runTwo, "report", agentapi.JobOnDeploy_JOB_ON_DEPLOY_WAIT) }
	r.pass(t.Context())
	at.later()
	r.pass(t.Context())
	w := r.waits(t).Review
	if w == nil || w.RequestID == rec.RequestID || w.Waits.Runs[0].ID != runTwo {
		t.Fatalf("%+v", w)
	}
	r.host.ApplyRefusal, r.host.OnApply = nil, nil
	r.ended()
	at.later()
	r.pass(t.Context())
	if got := r.record(t, w.RequestID); !got.Succeeded() {
		t.Fatalf("%+v", got)
	}
}

func TestOnlyWhoMayDeployCancels(t *testing.T) {
	t.Parallel()
	r, _, _ := waitRig(t)
	if err := r.CancelWait(t.Context(), r.stack(t), "admin"); !errors.Is(err, ErrNothingWaits) {
		t.Fatal(err)
	}
}

func TestNothingIsAskedWhileNothingWaits(t *testing.T) {
	t.Parallel()
	r, at, _ := waitRig(t)
	for range 3 {
		if next := r.pass(t.Context()); !next.IsZero() {
			t.Fatal("a next pass with nothing to wait for", next)
		}
		at.later()
	}
	if n := r.host.JobCalls.Load(); n != 0 {
		t.Fatalf("asked %d times", n)
	}
}

func TestASilentHostIsAskedLessOften(t *testing.T) {
	t.Parallel()
	r, at, _ := waitRig(t)
	waits(t, r)
	r.host.JobsErr = status.Error(codes.Unavailable, "gone")
	var pauses []time.Duration
	for range 7 {
		next := r.pass(t.Context())
		pauses = append(pauses, next.Sub(at.at))
		at.at = next
	}
	want := []time.Duration{askEvery, 2 * askEvery, 4 * askEvery, 8 * askEvery, 16 * askEvery, askSlow, askSlow}
	if !slices.Equal(pauses, want) {
		t.Errorf("paused %v", pauses)
	}
}

// The loop sleeps until something waits, and ends with its context.
func TestTheLoopSleepsUntilSomethingWaits(t *testing.T) {
	t.Parallel()
	r, _, _ := waitRig(t)
	slept := make(chan time.Duration, 8)
	r.waiter.after = func(d time.Duration) <-chan time.Time {
		slept <- d
		return nil
	}
	// Set up first: the loop looks at the host as it starts.
	r.running(runOne, "backup", agentapi.JobOnDeploy_JOB_ON_DEPLOY_WAIT)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); r.RunWaits(ctx) }()
	select {
	case d := <-slept:
		t.Fatal("a timer with nothing waiting", d)
	default:
	}
	reviewAndWait(t, r)
	if d := <-slept; d <= 0 || d > askEvery {
		t.Error("slept", d)
	}
	cancel()
	<-done
}

func held(t *testing.T, r *rig) {
	t.Helper()
	r.running(runOne, "backup", agentapi.JobOnDeploy_JOB_ON_DEPLOY_ASK)
}

// gitHeld is a Git stack with auto-deploy whose commit waits for a job.
func gitHeld(t *testing.T) (*rig, *clock, store.StackID) {
	t.Helper()
	r, at, _ := waitRig(t)
	push := r.gitRepo(t)
	push("amends \"y\"\n")
	held(t, r)
	out, err := r.AutoDeployGit(t.Context(), "g")
	if err != nil || out.Held == nil || out.Held.Job() != "backup" || r.host.Applies != 0 {
		t.Fatalf("%+v, %v", out, err)
	}
	return r, at, "g"
}

func TestGitAutoDeployWaits(t *testing.T) {
	r, at, id := gitHeld(t)
	plans := len(r.host.PlanReqs)
	out, err := r.AutoDeployGit(t.Context(), id)
	if err != nil || out.Held == nil || len(r.host.PlanReqs) != plans {
		t.Fatalf("a poll planned again: %+v, %v", out, err)
	}
	if status, ok := gitAutoStatus(out, err, r.Reason, at.at); !ok || status.State != "waits" || status.Job != "backup" {
		t.Errorf("%+v", status)
	}
	r.ended()
	at.later()
	r.pass(t.Context())
	if r.host.Applies != 1 || len(r.host.Applied.GetStopRuns()) != 0 {
		t.Fatalf("applies %d, %v", r.host.Applies, r.host.Applied.GetStopRuns())
	}
	if w := r.held.all()[id]; w.waits() {
		t.Errorf("still listed: %+v", w)
	}
}

func TestGitAutoDeployStopsWaiting(t *testing.T) {
	for name, drop := range map[string]func(*testing.T, *rig, store.StackID){
		"auto-deploy is paused": func(t *testing.T, r *rig, id store.StackID) { testutil.OK(t, r.PauseAutoDeploy(id)) },
		"the stack is deleted":  func(t *testing.T, r *rig, id store.StackID) { testutil.OK(t, r.stacks.Delete(id)) },
		"the stack moved": func(t *testing.T, r *rig, id store.StackID) {
			testutil.OK(t, r.stacks.SetHost(id, "h1"))
		},
		"cancelled": func(t *testing.T, r *rig, id store.StackID) {
			st, err := r.stacks.Get(id)
			testutil.OK(t, err)
			testutil.OK(t, r.CancelWait(t.Context(), st, "admin"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, at, id := gitHeld(t)
			drop(t, r, id)
			calls := r.host.JobCalls.Load()
			r.ended()
			at.later()
			r.pass(t.Context())
			if r.host.Applies != 0 || r.host.JobCalls.Load() != calls || r.held.all()[id].waits() {
				t.Fatalf("applies %d, asked %d, %+v", r.host.Applies, r.host.JobCalls.Load()-calls, r.held.all()[id])
			}
			if name == "cancelled" {
				if out, err := r.AutoDeployGit(t.Context(), id); err != nil || !out.Cancelled || r.host.Applies != 0 {
					t.Errorf("a cancelled commit was deployed: %+v, %v", out, err)
				}
			}
		})
	}
}

func TestNewerWorkReplacesOlderAndASaveDoesNotReplaceADeploy(t *testing.T) {
	t.Parallel()
	r, at, _ := waitRig(t)
	st := r.stack(t)
	work := func(id string, asked time.Time) Held {
		return Held{Kind: HeldRequest, Host: hostdeploy.LocalHost, Request: id, Asked: asked, Runs: []hostdeploy.HeldRun{{ID: runOne, Job: "backup"}}}
	}
	testutil.OK(t, r.HoldWork(t.Context(), st, work("deploy", at.at), false))
	testutil.OK(t, r.HoldWork(t.Context(), st, work("save", at.at), true))
	testutil.OK(t, r.HoldWork(t.Context(), st, work("newer", at.at.Add(time.Minute)), false))
	if err := r.HoldWork(t.Context(), st, work("older", at.at.Add(-time.Minute)), false); !errors.Is(err, ErrReplacedWait) {
		t.Fatal(err)
	}
	if w := r.waits(t); w.Deploy.Request != "newer" || w.Save.Request != "save" {
		t.Fatalf("%+v %+v", w.Deploy, w.Save)
	}
}

func TestAnUpdateIsHeldByARun(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.host.RunsTwoImages(hosttest.NewImage())
	r.deploy(t)
	r.host.Existing = []*agentapi.Container{{Id: "web", Name: "web-web", Stack: "web", State: "running", Status: "Up 1 hour", Labels: map[string]string{"dill.stack": "web", "dill.service": "web"}}}
	r.running(runOne, "backup", agentapi.JobOnDeploy_JOB_ON_DEPLOY_ASK)
	applies := r.host.Applies
	out, err := r.UnattendedUpdate(t.Context(), "web", "schedule: nightly", nil)
	if hostdeploy.HeldBy(out, err) == nil || out.Sent || r.host.Applies != applies {
		t.Fatalf("%+v, %v", out, err)
	}
}

// A stack that was never deployed lists the run of a job started by hand, and
// knows no jobs.
func TestAWaitEndsForAStackNeverDeployed(t *testing.T) {
	t.Parallel()
	r, at, _ := waitRig(t)
	r.running(runOne, "seed", waitJob)
	r.host.Jobs.Known = false
	rec := reviewAndWait(t, r)
	r.pass(t.Context())
	if r.host.Applies != 0 {
		t.Fatal("applied while the job ran")
	}
	r.host.Jobs, r.host.PlanRuns = &agentapi.Jobs{}, nil
	r.next(t, at)
	if got := r.record(t, rec.RequestID); r.host.Applies != 1 || !got.Succeeded() {
		t.Fatalf("applies %d, %+v", r.host.Applies, got)
	}
}
