package deploys

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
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

// outcome closes once a request of action has its record written with how it
// ended: the loop does not wait for what it sent, and a test that ends before it
// cannot remove its folders.
func (r *rig) outcome(action hostdeploy.Action) <-chan struct{} {
	got, once := make(chan struct{}), sync.Once{}
	heard := r.Requests.OnEnded
	r.Requests.OnEnded = func(rec *hostdeploy.Record) {
		heard(rec)
		if rec.ActionName() == action {
			once.Do(func() { close(got) })
		}
	}
	return got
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
	started := r.outcome(hostdeploy.ActionJobStart)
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

var silence = status.Error(codes.Unavailable, "no answer")

// A host that does not answer is looked at again, less often the longer, until
// it does.
func TestAStoppedJobIsLookedForUntilTheHostAnswers(t *testing.T) {
	t.Parallel()
	r, first := deployed(t)
	at := &clock{at: time.Now()}
	r.clock(at)
	r.stopped(first.RequestID)
	r.host.JobsErr = silence
	asked := func() int32 {
		before := r.host.JobCalls.Load()
		r.look(t.Context())
		return r.host.JobCalls.Load() - before
	}
	if asked() != 1 {
		t.Fatal("not looked at")
	}
	const m = time.Minute
	for _, pause := range []time.Duration{m / 4, m / 2, m, 2 * m, 4 * m, 5 * m, 5 * m} {
		at.at = at.at.Add(pause - time.Second)
		if n := asked(); n != 0 {
			t.Fatalf("asked %d times before %v", n, pause)
		}
		at.at = at.at.Add(time.Second)
		if n := asked(); n != 1 {
			t.Fatalf("asked %d times after %v", n, pause)
		}
	}
	r.host.JobsErr = nil
	at.at = at.at.Add(askSlow)
	r.look(t.Context())
	if startsOf(r) == 0 {
		t.Fatal("not started", r.NotStartedAgain("web"))
	}
	at.at = at.at.Add(time.Hour)
	if n := asked(); n != 0 {
		t.Fatalf("asked %d times once answered", n)
	}
}

// Whoever plans the stack as the job is about to start takes the place of that
// start, of which nothing was sent: it is made again.
func TestAStartThatAPlanTookThePlaceOfIsMadeAgain(t *testing.T) {
	t.Parallel()
	r, first := deployed(t)
	at := &clock{at: time.Now()}
	r.clock(at)
	r.stopped(first.RequestID)
	approval, planned := r.Requests.Approval, false
	r.Requests.Approval = func(id store.StackID) (*store.Approval, error) {
		// Between the plan of the start and its sending nobody has the stack.
		if !planned && !r.Requests.Locked(id) {
			planned = true
			in, _, err := r.input(t.Context(), id, hostdeploy.PlanInput{Actor: "sam", Action: hostdeploy.ActionUp})
			if err == nil {
				_, err = r.Requests.Plan(t.Context(), in)
			}
			if err != nil {
				t.Error(err)
			}
		}
		return approval(id)
	}
	r.askStartDue("web")
	r.look(t.Context())
	if !planned || startsOf(r) != 0 {
		t.Fatalf("planned %v, %d applies", planned, r.host.Applies)
	}
	at.at = at.at.Add(askEvery)
	r.look(t.Context())
	if startsOf(r) == 0 || len(r.NotStartedAgain("web")) != 0 {
		t.Fatal("not started", r.NotStartedAgain("web"))
	}
}

// A refusal is an answer, and a paired host that is not connected is looked at
// when it connects: neither is asked again.
func TestOnlyAReachableHostThatDidNotAnswerIsAskedAgain(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(*testing.T, *rig){
		"the start is refused": func(t *testing.T, r *rig) {
			r.host.Outcome = hostdeploy.OutcomeFailed
			out, err := r.Run(t.Context(), "web", "sam", hostdeploy.ActionUp, "", nil)
			testutil.OK(t, err)
			r.stopped(out.Record.RequestID)
		},
		"the listing is refused": func(_ *testing.T, r *rig) {
			r.host.JobsRefusal = &agentapi.Refusal{Reason: "not_supported"}
		},
		"a paired host is not connected": func(t *testing.T, r *rig) {
			r.pair(t)
			r.deps.Hosts.Paired = away{r.deps.Hosts.Paired}
			r.host.JobsErr = silence
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, first := deployed(t)
			at := &clock{at: time.Now()}
			r.clock(at)
			r.stopped(first.RequestID)
			set(t, r)
			r.askStartDue("web")
			r.look(t.Context())
			calls := r.host.JobCalls.Load()
			at.at = at.at.Add(time.Hour)
			if next := r.startDueAsked(t.Context()); !next.IsZero() {
				t.Error("to be looked at again at", next)
			}
			r.waiter.going.Wait()
			if r.host.JobCalls.Load() != calls {
				t.Error("asked again")
			}
		})
	}
}

// away is a directory whose hosts are not connected.
type away struct{ hosts.Directory }

func (away) Client(string) (agentapi.HostServiceClient, error) { return nil, hosts.ErrNotConnected }

// A start the host has under way is asked about again, and never sent again.
func TestAStartUnderWayIsAskedAbout(t *testing.T) {
	t.Parallel()
	r, first := deployed(t)
	at := &clock{at: time.Now()}
	r.clock(at)
	r.look(t.Context())
	r.stopped(first.RequestID)
	r.host.NoResult = true
	r.StartDue(t.Context(), "web")
	applies := r.host.Applies
	if startsOf(r) == 0 {
		t.Fatal(r.NotStartedAgain("web"))
	}
	r.host.Answered = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: "running"}}}
	for range 2 {
		at.at = at.at.Add(askSlow)
		r.look(t.Context())
		if next := r.startDueAsked(t.Context()); next.IsZero() || r.host.Applies != applies {
			t.Fatalf("next %v, applies %d", next, r.host.Applies-applies)
		}
	}
	// As Dill: the start cleared the mark.
	r.host.Runs[0].Replacement = r.host.Applied.GetRequestId()
	r.host.Answered = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: "succeeded"}}}
	at.at = at.at.Add(askSlow)
	r.look(t.Context())
	if next := r.startDueAsked(t.Context()); !next.IsZero() || r.host.Applies != applies {
		t.Fatalf("next %v, applies %d", next, r.host.Applies-applies)
	}
}

// The loop wakes for a silent host, and ends with Brine.
func TestTheLoopLooksAgainAtASilentHost(t *testing.T) {
	t.Parallel()
	r, first := deployed(t)
	r.stopped(first.RequestID)
	r.host.JobsErr = silence
	var passed atomic.Int64
	start := time.Now()
	r.waiter.now = func() time.Time { return start.Add(time.Duration(passed.Load())) }
	slept, wake := make(chan time.Duration, 64), make(chan time.Time)
	r.waiter.after = func(d time.Duration) <-chan time.Time {
		slept <- d
		return wake
	}
	started := r.outcome(hostdeploy.ActionJobStart)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); r.RunWaits(ctx) }()
	defer func() { cancel(); <-done }()
	soon := time.After(20 * time.Second)
	select {
	case d := <-slept:
		if d != askEvery {
			t.Fatal("slept", d)
		}
	case <-soon:
		t.Fatal("never looks again")
	}
	r.host.JobsErr = nil
	passed.Store(int64(askEvery))
	wake <- time.Time{}
	select {
	case <-started:
	case <-soon:
		t.Fatal("not started")
	}
}
