package server

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

type fakeAutoDeployWeb struct {
	mu      sync.Mutex
	passes  map[string]int
	noted   map[string]deploys.AutoDeployStatus
	block   chan struct{}
	err     error
	commit  string
	sent    bool
	started chan string
}

func (f *fakeAutoDeployWeb) AutoDeploys(st *store.Stack) bool {
	return st.Git != nil && st.Git.AutoDeploy
}

func (f *fakeAutoDeployWeb) AutoDeployGit(ctx context.Context, name string) (deploys.AutoDeployResult, error) {
	f.mu.Lock()
	f.passes[name]++
	block, started := f.block, f.started
	out := deploys.AutoDeployResult{Commit: f.commit, Deploy: hostdeploy.AutomateResult{Sent: f.sent}}
	err := f.err
	f.mu.Unlock()
	if started != nil {
		started <- name
	}
	if block != nil {
		<-block
	}
	return out, err
}

func (f *fakeAutoDeployWeb) NoteAutoDeploy(name string, s deploys.AutoDeployStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noted == nil {
		f.noted = map[string]deploys.AutoDeployStatus{}
	}
	if s.State == "" {
		delete(f.noted, name)
		return
	}
	f.noted[name] = s
}

func (f *fakeAutoDeployWeb) count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.passes[name]
}

type listedStacks []*store.Stack

func (l listedStacks) List() ([]*store.Stack, error) { return l, nil }

func autoStack(name, interval string, on bool) *store.Stack {
	return &store.Stack{Name: name, Git: &store.GitSource{AutoDeploy: on, PollInterval: interval}}
}

func newTestDeployer(f *fakeAutoDeployWeb, stacks listedStacks, now *time.Time, logs *[]string) *gitAutoDeployer {
	g := &gitAutoDeployer{
		web: f, stacks: stacks, now: func() time.Time { return *now },
		logf:   func(format string, a ...any) { *logs = append(*logs, fmt.Sprintf(format, a...)) },
		reason: func(err error) string { return "fixed_reason" },
		due:    map[string]time.Time{}, logged: map[string]string{}, running: map[string]chan struct{}{}, owed: map[string]bool{},
	}
	return g
}

// Each stack is pulled on its own interval, only while auto-deploy is on.
func TestGitAutoDeployPollsEachStackOnItsInterval(t *testing.T) {
	f := &fakeAutoDeployWeb{passes: map[string]int{}}
	now := time.Unix(1_700_000_000, 0)
	var logs []string
	g := newTestDeployer(f, listedStacks{autoStack("a", "2m", true), autoStack("b", "", true), autoStack("off", "1m", false)}, &now, &logs)
	ctx := context.Background()
	step := func(d time.Duration) {
		now = now.Add(d)
		g.poll(ctx)
		g.workers.Wait()
	}
	step(0)
	if f.count("a") != 1 || f.count("b") != 1 || f.count("off") != 0 {
		t.Fatalf("first poll: %v", f.passes)
	}
	step(time.Minute)
	if f.count("a") != 1 || f.count("b") != 1 {
		t.Fatalf("before the interval: %v", f.passes)
	}
	step(time.Minute) // a's 2m
	if f.count("a") != 2 || f.count("b") != 1 {
		t.Fatalf("a's interval: %v", f.passes)
	}
	step(3 * time.Minute) // b's default 5m
	if f.count("b") != 2 {
		t.Fatalf("the default interval: %v", f.passes)
	}
}

func TestGitPollIntervalHasADefaultAndAFloor(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 5 * time.Minute, "soon": 5 * time.Minute, "-1m": 5 * time.Minute, "10s": time.Minute, " 15m ": 15 * time.Minute} {
		if got := gitPollInterval(&store.GitSource{PollInterval: in}); got != want {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}

// A pass still running is not started again, however long it takes.
func TestGitAutoDeployRunsOnePassPerStackAtATime(t *testing.T) {
	f := &fakeAutoDeployWeb{passes: map[string]int{}, block: make(chan struct{}), started: make(chan string, 4)}
	now := time.Unix(1_700_000_000, 0)
	var logs []string
	g := newTestDeployer(f, listedStacks{autoStack("a", "1m", true)}, &now, &logs)
	g.poll(context.Background())
	<-f.started
	now = now.Add(10 * time.Minute)
	g.poll(context.Background())
	if f.count("a") != 1 {
		t.Fatalf("a second pass started: %d", f.count("a"))
	}
	close(f.block)
	g.workers.Wait()
	now = now.Add(time.Minute)
	g.poll(context.Background())
	g.workers.Wait()
	if f.count("a") != 2 {
		t.Fatalf("after the pass: %d", f.count("a"))
	}
}

// The same refusal is tried again every interval, since nothing was sent, but
// is logged once, in a fixed word; a new commit or reason is logged again.
func TestGitAutoDeployLogsARepeatedRefusalOnce(t *testing.T) {
	f := &fakeAutoDeployWeb{passes: map[string]int{}, commit: "abc1234", err: errors.New("dill's own words")}
	now := time.Unix(1_700_000_000, 0)
	var logs []string
	g := newTestDeployer(f, listedStacks{autoStack("a", "1m", true)}, &now, &logs)
	for range 3 {
		g.poll(context.Background())
		g.workers.Wait()
		now = now.Add(time.Minute)
	}
	if f.count("a") != 3 || len(logs) != 1 || logs[0] != `git auto-deploy: stack "a" at abc1234 not deployed: fixed_reason` {
		t.Fatalf("passes %d, logs %q", f.count("a"), logs)
	}
	f.mu.Lock()
	f.commit, f.err, f.sent = "def5678", nil, true
	f.mu.Unlock()
	g.poll(context.Background())
	g.workers.Wait()
	if len(logs) != 2 || logs[1] != `git auto-deploy: stack "a" at def5678 deployed` {
		t.Fatalf("logs %q", logs)
	}
}

// run returns once its context ends and the passes in flight finish.
func TestGitAutoDeployStopsWithItsContext(t *testing.T) {
	f := &fakeAutoDeployWeb{passes: map[string]int{}, block: make(chan struct{}), started: make(chan string, 1)}
	now := time.Unix(1_700_000_000, 0)
	var logs []string
	g := newTestDeployer(f, listedStacks{autoStack("a", "1m", true)}, &now, &logs)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); g.run(ctx) }()
	<-f.started
	cancel()
	select {
	case <-done:
		t.Fatal("run returned with a pass in flight")
	case <-time.After(50 * time.Millisecond):
	}
	close(f.block)
	<-done
}

// What a pass came to, for the stack's pages: a refusal in a fixed word, a sent
// deploy from its record, and nothing when auto-deploy is off.
func TestGitAutoStatusSaysWhatAPassCameTo(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	sentAt := now.Add(-time.Hour)
	reason := func(error) string { return "plan_refused" }
	final := func(outcome hostdeploy.Outcome, why hostdeploy.Reason) *hostdeploy.Record {
		return &hostdeploy.Record{State: hostdeploy.StateRecorded, Outcome: outcome, Reason: why, SentAt: &sentAt}
	}
	for name, c := range map[string]struct {
		out  deploys.AutoDeployResult
		err  error
		want deploys.AutoDeployStatus
		ok   bool
	}{
		"refused":       {deploys.AutoDeployResult{Commit: "abc1234"}, errors.New("x"), deploys.AutoDeployStatus{Commit: "abc1234", State: "refused", Reason: "plan_refused", At: now}, true},
		"pull failed":   {deploys.AutoDeployResult{}, deploys.ErrGitPull, deploys.AutoDeployStatus{State: "refused", Reason: "plan_refused", At: now}, true},
		"off":           {deploys.AutoDeployResult{}, deploys.ErrAutoDeployOff, deploys.AutoDeployStatus{}, false},
		"succeeded":     {deploys.AutoDeployResult{Commit: "abc1234", Deploy: hostdeploy.AutomateResult{Sent: true, Record: final(hostdeploy.OutcomeSucceeded, "")}}, nil, deploys.AutoDeployStatus{Commit: "abc1234", State: "succeeded", At: now}, true},
		"failed":        {deploys.AutoDeployResult{Commit: "abc1234", Deploy: hostdeploy.AutomateResult{Sent: true, Record: final(hostdeploy.OutcomeFailed, "engine_error")}}, nil, deploys.AutoDeployStatus{Commit: "abc1234", State: "failed", Reason: "engine_error", At: now}, true},
		"sent, unknown": {deploys.AutoDeployResult{Commit: "abc1234", Deploy: hostdeploy.AutomateResult{Sent: true, Record: &hostdeploy.Record{State: hostdeploy.StateSending}}}, context.Canceled, deploys.AutoDeployStatus{Commit: "abc1234", State: "unknown", Reason: "plan_refused", At: now}, true},
		"already sent":  {deploys.AutoDeployResult{Commit: "abc1234", AlreadySent: true, Sent: final(hostdeploy.OutcomeFailed, "")}, nil, deploys.AutoDeployStatus{Commit: "abc1234", State: "failed", Reason: "failed", At: sentAt}, true},
	} {
		got, ok := gitAutoStatus(c.out, c.err, reason, now)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: %+v %v, want %+v %v", name, got, ok, c.want, c.ok)
		}
	}
}

// A lock that stayed busy is not reported as a failed pull.
func TestGitAutoDeployReasonOfABusyStack(t *testing.T) {
	for err, want := range map[error]string{deploys.ErrGitBusy: "stack_busy", deploys.ErrGitPull: "git_pull_failed"} {
		if got := gitAutoDeployReason(nil, fmt.Errorf("%w: x", err)); got != want {
			t.Errorf("%v: %s, want %s", err, got, want)
		}
	}
}

// The poller hands each pass to the pages, and forgets a stack that turned
// auto-deploy off.
func TestGitAutoDeployNotesEachPassAndForgetsAStackTurnedOff(t *testing.T) {
	f := &fakeAutoDeployWeb{passes: map[string]int{}, commit: "abc1234", err: errors.New("x")}
	now := time.Unix(1_700_000_000, 0)
	var logs []string
	stacks := listedStacks{autoStack("a", "1m", true)}
	g := newTestDeployer(f, stacks, &now, &logs)
	g.poll(context.Background())
	g.workers.Wait()
	if s := f.noted["a"]; s.State != "refused" || s.Reason != "fixed_reason" || s.Commit != "abc1234" {
		t.Fatalf("noted %+v", f.noted)
	}
	stacks[0].Git.AutoDeploy = false
	g.poll(context.Background())
	if _, ok := f.noted["a"]; ok {
		t.Fatalf("still noted: %+v", f.noted)
	}
}

// A push that arrives while Brine stops adds no pass to the ones waited for.
func TestGitAutoDeployRunNowAfterStopping(t *testing.T) {
	f := &fakeAutoDeployWeb{passes: map[string]int{}}
	now := time.Unix(1_700_000_000, 0)
	var logs []string
	g := newTestDeployer(f, listedStacks{}, &now, &logs)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var pushes sync.WaitGroup
	for i := range 20 {
		pushes.Go(func() { _, _ = g.runNow(context.Background(), fmt.Sprint(i)) })
	}
	g.run(ctx)
	pushes.Wait()
	if _, err := g.runNow(context.Background(), "late"); !errors.Is(err, deploys.ErrGitBusy) || f.count("late") != 0 {
		t.Fatalf("a pass after stopping: %d, %v", f.count("late"), err)
	}
}

// A push that could not be deployed at once is pulled on the next tick, however
// long the stack's interval, and again while the stack is still busy.
func TestGitAutoDeployOwesAPush(t *testing.T) {
	f := &fakeAutoDeployWeb{passes: map[string]int{}}
	now := time.Unix(1_700_000_000, 0)
	var logs []string
	g := newTestDeployer(f, listedStacks{autoStack("a", "1h", true)}, &now, &logs)
	ctx := context.Background()
	busy := errors.New("busy")
	g.reason = func(err error) string {
		if errors.Is(err, busy) {
			return "stack_busy"
		}
		return "fixed_reason"
	}
	step := func(want int, why string) {
		t.Helper()
		now = now.Add(gitAutoDeployTick)
		g.poll(ctx)
		g.workers.Wait()
		if got := f.count("a"); got != want {
			t.Fatalf("%s: %d passes, want %d", why, got, want)
		}
	}
	step(1, "first poll")
	step(1, "nothing owed")

	// The push's own pass finds the stack busy.
	f.err = busy
	_, _ = g.runNow(ctx, "a")
	step(3, "after a busy push")
	step(4, "still busy")
	f.err = nil
	step(5, "free")
	step(5, "settled")

	// The push gives up waiting for a pass that runs.
	f.block, f.started = make(chan struct{}), make(chan string, 2)
	g.owe("a")
	g.poll(ctx)
	<-f.started
	gaveUp, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := g.runNow(gaveUp, "a"); !errors.Is(err, deploys.ErrGitBusy) {
		t.Fatal(err)
	}
	step0 := f.count("a")
	g.poll(ctx)
	if f.count("a") != step0 {
		t.Fatal("two passes at once")
	}
	close(f.block)
	g.workers.Wait()
	f.block, f.started = nil, nil
	step(step0+1, "after the running pass")
}
