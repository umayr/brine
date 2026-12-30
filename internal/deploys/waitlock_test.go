package deploys

import (
	"context"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// atLock closes reached once something waits for a stack's lock with it.
type atLock struct {
	context.Context
	once    sync.Once
	reached chan struct{}
}

func waitingAtLock(ctx context.Context) *atLock {
	return &atLock{Context: ctx, reached: make(chan struct{})}
}

func (c *atLock) Done() <-chan struct{} {
	pc := make([]uintptr, 1)
	if n := runtime.Callers(2, pc); n > 0 {
		if f, _ := runtime.CallersFrames(pc).Next(); strings.HasSuffix(f.Function, ".lockCtx") {
			c.once.Do(func() { close(c.reached) })
		}
	}
	return c.Context.Done()
}

// within fails the test where do does not return, which only a deadlock does.
func within(t *testing.T, what string, do func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); do() }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal(what, "was held up")
	}
}

func otherStack(t *testing.T, r *rig) *store.Stack {
	t.Helper()
	testutil.Create(t, r.stacks, "other", "amends \"x\"\n")
	st, err := r.stacks.Get("other")
	testutil.OK(t, err)
	return st
}

// A stack's lock, which a plan can hold for minutes, holds up nothing of
// another stack.
func TestAHeldStackHoldsUpNoOtherStacksWaits(t *testing.T) {
	t.Parallel()
	r, _, _ := waitRig(t)
	other := otherStack(t, r)
	r.running(runOne, "backup", waitJob)
	st := r.stack(t)
	rec, err := r.Review(t.Context(), st, hostdeploy.PlanInput{Stack: "web", Actor: "admin", Action: hostdeploy.ActionUp}, nil)
	testutil.OK(t, err)
	unlock, err := r.Requests.Hold(t.Context(), "web")
	testutil.OK(t, err)
	asking, done := waitingAtLock(t.Context()), make(chan error, 1)
	go func() {
		_, err := r.WaitForJobs(asking, st, hostdeploy.ApplyInput{RequestID: rec.RequestID, Actor: "admin"}, false)
		done <- err
	}()
	<-asking.reached
	within(t, "what waits at another stack", func() {
		_, err = r.Waiting(other)
	})
	testutil.OK(t, err)
	unlock()
	testutil.OK(t, <-done)
	r.stillWaits(t, rec)
}

// Nor does it hold up the loop or the others, for a review that was declined
// and is to wait again.
func TestAHeldStackHoldsUpNoWaitThatGoesOn(t *testing.T) {
	t.Parallel()
	r, at, _ := waitRig(t)
	other := otherStack(t, r)
	rec := waits(t, r)
	r.ended()
	r.host.ApplyRefusal = &agentapi.Refusal{Reason: "job_running"}
	r.host.OnApply = func() { r.running(runTwo, "report", waitJob) }
	r.pass(t.Context())
	r.host.ApplyRefusal, r.host.OnApply = nil, nil
	unlock, err := r.Requests.Hold(t.Context(), "web")
	testutil.OK(t, err)
	ctx, passed := waitingAtLock(t.Context()), make(chan struct{})
	at.later()
	go func() { defer close(passed); r.pass(ctx) }()
	// Either it waits for the lock or it goes by; neither holds up the other.
	select {
	case <-ctx.reached:
	case <-passed:
	}
	within(t, "what waits at another stack", func() { _, err = r.Waiting(other) })
	testutil.OK(t, err)
	within(t, "the loop", func() { <-passed })
	unlock()
	r.next(t, at)
	if w := r.waits(t).Review; w == nil || w.RequestID == rec.RequestID || w.Waits.Runs[0].ID != runTwo {
		t.Fatalf("%+v", w)
	}
}

// A Brine that stops between marking a review and listing it lists it when it
// starts.
func TestAMarkedReviewThatIsNotListedGoesOn(t *testing.T) {
	t.Parallel()
	r, at, who := waitRig(t)
	r.running(runOne, "backup", waitJob)
	rec, err := r.Review(t.Context(), r.stack(t), hostdeploy.PlanInput{Stack: "web", Actor: "admin", Action: hostdeploy.ActionUp}, nil)
	testutil.OK(t, err)
	vars, err := r.Variables("web")
	testutil.OK(t, err)
	grant, _ := who.Grant(t.Context())
	_, err = r.Requests.MarkWaiting(t.Context(), hostdeploy.ApplyInput{Stack: "web", RequestID: rec.RequestID, Host: hostdeploy.LocalHost, Actor: "admin", Variables: vars},
		hostdeploy.Wait{By: "admin", Person: grant})
	testutil.OK(t, err)
	s, err := New(r.deps)
	testutil.OK(t, err)
	r.Service = s
	r.clock(at)
	r.ended()
	applied := r.outcome(hostdeploy.ActionUp)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); r.RunWaits(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-applied:
	case <-time.After(20 * time.Second):
		t.Fatal("it never went on")
	}
}

// Work that begins to wait while a cancel waits for the stack's lock is ended
// with the rest, not only unlisted.
func TestACancelEndsWhatBeganToWaitMeanwhile(t *testing.T) {
	t.Parallel()
	r, at, _ := waitRig(t)
	waits(t, r)
	unlock, err := r.Requests.Hold(t.Context(), "web")
	testutil.OK(t, err)
	cancelling, done := waitingAtLock(t.Context()), make(chan error, 1)
	st := r.stack(t)
	go func() { done <- r.CancelWait(cancelling, st, "admin") }()
	<-cancelling.reached
	testutil.OK(t, r.HoldWork(t.Context(), st, Held{Kind: HeldGit, Host: hostdeploy.LocalHost, Commit: "abc", Asked: at.at}, false))
	unlock()
	testutil.OK(t, <-done)
	if got := r.last["web"]; got.State != "refused" || got.Reason != hostdeploy.WaitCancelled {
		t.Fatalf("%+v", got)
	}
}
