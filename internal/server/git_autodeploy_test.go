package server

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
)

type fakeAutoDeployWeb struct {
	mu      sync.Mutex
	passes  map[string]int
	block   chan struct{}
	err     error
	commit  string
	sent    bool
	started chan string
}

func (f *fakeAutoDeployWeb) GitAutoDeploys(st *store.Stack) bool {
	return st.Git != nil && st.Git.AutoDeploy
}

func (f *fakeAutoDeployWeb) AutoDeployGit(ctx context.Context, name string) (web.GitAutoDeployResult, error) {
	f.mu.Lock()
	f.passes[name]++
	block, started := f.block, f.started
	out := web.GitAutoDeployResult{Commit: f.commit, Deploy: hostdeploy.AutomateResult{Sent: f.sent}}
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
		due:    map[string]time.Time{}, logged: map[string]string{}, running: map[string]bool{},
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

// Where this machine reviews every local deploy, a local stack is not deployed
// unattended, as a webhook's is not; a host stack still is.
func TestGitAutoDeployLeavesLocalStacksToAReviewWhereOneIsSetUp(t *testing.T) {
	f := &fakeAutoDeployWeb{passes: map[string]int{}}
	now := time.Unix(1_700_000_000, 0)
	var logs []string
	host := autoStack("remote", "1m", true)
	host.Host = "h1"
	g := newTestDeployer(f, listedStacks{autoStack("local", "1m", true), host}, &now, &logs)
	g.localReview = true
	for range 2 {
		g.poll(context.Background())
		g.workers.Wait()
		now = now.Add(time.Minute)
	}
	if f.count("local") != 0 || f.count("remote") != 2 || len(logs) != 1 || logs[0] != `git auto-deploy: stack "local" at unknown revision not deployed: interactive_review_required` {
		t.Fatalf("passes %v, logs %q", f.passes, logs)
	}
}
