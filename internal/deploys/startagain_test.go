package deploys

import (
	"context"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/testutil"
)

// stopped has the host say that a deploy stopped the run of "backup", which
// nobody has started since.
func (r *rig) stopped(by string) {
	r.host.Jobs = &agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{{Name: "backup", Manual: true}}}
	r.host.Runs = []*agentapi.JobRun{{Id: runOne, Job: "backup", State: agentapi.JobRunState_JOB_RUN_STATE_STOPPED, StoppedByDeploy: by, ReplacementDue: true}}
}

// look runs what a pass of the loop starts.
func (r *rig) look(ctx context.Context) {
	r.startDueAsked(ctx)
	r.waiter.going.Wait()
}

func startsOf(r *rig) (n int) {
	if a := r.host.Applied; a.GetRequest().GetAction() == agentapi.DeployAction_DEPLOY_ACTION_JOB_START {
		n = r.host.Applies
	}
	return n
}

func TestAStoppedJobStartsAgainAfterTheDeploy(t *testing.T) {
	t.Parallel()
	r, _ := deployed(t)
	r.look(t.Context()) // the deploy asked: nothing was due
	r.host.OnApply = func() {
		if r.host.Applied.GetRequest().GetAction() == agentapi.DeployAction_DEPLOY_ACTION_UP {
			r.stopped(r.host.Applied.GetRequestId())
		}
	}
	out, err := r.Run(t.Context(), "web", "sam", hostdeploy.ActionUp, "", nil)
	testutil.OK(t, err)
	r.look(t.Context())
	a := r.host.Applied
	if a.GetRequest().GetAction() != agentapi.DeployAction_DEPLOY_ACTION_JOB_START || a.GetRequest().GetJobName() != "backup" ||
		a.GetCause() != agentapi.JobRunCause_JOB_RUN_CAUSE_AFTER_DEPLOY || a.GetActor() != "sam" || len(a.GetStopRuns()) != 0 {
		t.Fatalf("after %s: %v", out.Record.Outcome, a)
	}
	applies := r.host.Applies
	r.StartDue(t.Context(), "web")
	if r.host.Applies != applies || len(r.NotStartedAgain("web")) != 0 {
		t.Errorf("started twice: %d, %v", r.host.Applies-applies, r.NotStartedAgain("web"))
	}
}

func TestAStoppedJobStartsAgainAfterARollback(t *testing.T) {
	t.Parallel()
	r, _ := deployed(t)
	r.host.Outcome, r.host.Resources = hostdeploy.OutcomeFailed, []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app"}, State: "restored"}}
	out, err := r.Up(t.Context(), "web", "sam", true, false)
	testutil.OK(t, err)
	if out.Record.RollbackState() != hostdeploy.RolledBack {
		t.Fatal(out.Record.RollbackState())
	}
	r.host.Outcome, r.host.Resources = "", nil
	r.stopped(out.Record.RequestID)
	r.look(t.Context())
	if startsOf(r) == 0 {
		t.Fatal(r.NotStartedAgain("web"))
	}
}

func TestAStoppedJobWaitsForTheNextDeployAfterAFailure(t *testing.T) {
	t.Parallel()
	r, _ := deployed(t)
	r.host.Outcome = hostdeploy.OutcomeFailed
	out, err := r.Run(t.Context(), "web", "sam", hostdeploy.ActionUp, "", nil)
	testutil.OK(t, err)
	r.stopped(out.Record.RequestID)
	applies := r.host.Applies
	r.look(t.Context())
	if r.host.Applies != applies || r.NotStartedAgain("web")["backup"] == "" || r.host.Runs[0].Replacement != "" {
		t.Fatalf("applies %d, %v", r.host.Applies-applies, r.NotStartedAgain("web"))
	}
	r.host.Outcome = ""
	r.deploy(t)
	r.look(t.Context())
	if startsOf(r) == 0 || len(r.NotStartedAgain("web")) != 0 {
		t.Fatal(r.NotStartedAgain("web"))
	}
}

func TestAStoppedJobStartsAgainAfterARestartOfBrine(t *testing.T) {
	t.Parallel()
	r, first := deployed(t)
	r.stopped(first.RequestID)
	s, err := New(r.deps)
	testutil.OK(t, err)
	r.Service = s
	started := make(chan struct{}, 1)
	r.host.OnApply = func() { started <- struct{}{} }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); r.RunWaits(ctx) }()
	<-started
	cancel()
	<-done
	if got := r.host.Applied; got.GetCause() != agentapi.JobRunCause_JOB_RUN_CAUSE_AFTER_DEPLOY || got.GetActor() != "admin" {
		t.Fatal(got)
	}
}

func TestAPairedHostIsLookedAtWhenItConnects(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.pair(t)
	for _, c := range []struct {
		connected bool
		asked     int
	}{{false, 0}, {true, 1}, {true, 0}, {false, 0}, {true, 1}} {
		r.HostSeen("h1", c.connected)
		before := r.host.JobCalls.Load()
		r.look(t.Context())
		if got := int(r.host.JobCalls.Load() - before); got != c.asked {
			t.Fatalf("connected %v: asked %d times", c.connected, got)
		}
	}
}

func TestAStartWithoutAnAnswerIsNotSentAgain(t *testing.T) {
	t.Parallel()
	r, first := deployed(t)
	r.stopped(first.RequestID)
	r.host.NoResult = true
	r.StartDue(t.Context(), "web")
	applies := r.host.Applies
	if startsOf(r) == 0 || r.NotStartedAgain("web")["backup"] == "" {
		t.Fatal(r.NotStartedAgain("web"))
	}
	// The host still says it runs.
	r.host.Answered = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: "running"}}}
	r.StartDue(t.Context(), "web")
	if r.host.Applies != applies {
		t.Fatal("sent again with no answer to the first")
	}
}
