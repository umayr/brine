package deploys

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// passes stands in for the passes of an AutoDeployer.
type passes struct {
	mu      sync.Mutex
	of      map[string]int
	block   chan struct{}
	err     error
	commit  string
	sent    bool
	started chan string
}

func (f *passes) deploy(_ context.Context, id store.StackID) (AutoDeployResult, error) {
	name := string(id) // these stacks' IDs are their names
	f.mu.Lock()
	f.of[name]++
	block, started := f.block, f.started
	out := AutoDeployResult{Commit: f.commit, Deploy: hostdeploy.AutomateResult{Sent: f.sent}}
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

func (f *passes) count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.of[name]
}

// gitStack makes a Git stack, whose checkout has no history.
func (r *rig) gitStack(t *testing.T, name, interval string, on bool) {
	t.Helper()
	repo := testutil.Repo(t, r.stacks, name)
	testutil.OK(t, errors.Join(os.MkdirAll(repo, 0o700), os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("x\n"), 0o600)))
	src := &store.GitSource{URL: "https://example.invalid/x.git", Branch: "main", AutoDeploy: on, PollInterval: interval}
	if _, err := r.stacks.CreateFromGit(store.StackID(name), "", name, src, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
}

// newDeployer is the schedule of a Service whose Git stacks, all with auto-deploy
// on, have these intervals.
func newDeployer(t *testing.T, f *passes, intervals map[string]string, now *time.Time, logs *[]string) *AutoDeployer {
	t.Helper()
	r := newRig(t)
	for name, interval := range intervals {
		r.gitStack(t, name, interval, true)
	}
	f.of = map[string]int{}
	g := NewAutoDeployer(r.Service, nil)
	g.deploy, g.now = f.deploy, func() time.Time { return *now }
	g.logf = func(format string, a ...any) { *logs = append(*logs, fmt.Sprintf(format, a...)) }
	return g
}

// Each stack is pulled on its own interval, only while auto-deploy is on.
func TestGitAutoDeployPollsEachStackOnItsInterval(t *testing.T) {
	t.Parallel()
	f := &passes{}
	now := time.Unix(1_700_000_000, 0)
	var logs []string
	g := newDeployer(t, f, map[string]string{"a": "2m", "b": "", "off": "1m"}, &now, &logs)
	testutil.OK(t, g.deploys.PauseAutoDeploy("off"))
	ctx := context.Background()
	step := func(d time.Duration) {
		now = now.Add(d)
		g.Poll(ctx)
		g.workers.Wait()
	}
	step(0)
	if f.count("a") != 1 || f.count("b") != 1 || f.count("off") != 0 {
		t.Fatalf("first poll: %v", f.of)
	}
	step(time.Minute)
	if f.count("a") != 1 || f.count("b") != 1 {
		t.Fatalf("before the interval: %v", f.of)
	}
	step(time.Minute) // a's 2m
	if f.count("a") != 2 || f.count("b") != 1 {
		t.Fatalf("a's interval: %v", f.of)
	}
	step(3 * time.Minute) // b's default 5m
	if f.count("b") != 2 {
		t.Fatalf("the default interval: %v", f.of)
	}
}

func TestGitPollIntervalHasADefaultAndAFloor(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]time.Duration{"": 5 * time.Minute, "soon": 5 * time.Minute, "-1m": 5 * time.Minute, "10s": time.Minute, " 15m ": 15 * time.Minute} {
		if got := gitPollInterval(&store.GitSource{PollInterval: in}); got != want {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}

// A pass still running is not started again, however long it takes.
func TestGitAutoDeployRunsOnePassPerStackAtATime(t *testing.T) {
	t.Parallel()
	f := &passes{block: make(chan struct{}), started: make(chan string, 4)}
	now := time.Unix(1_700_000_000, 0)
	var logs []string
	g := newDeployer(t, f, map[string]string{"a": "1m"}, &now, &logs)
	g.Poll(context.Background())
	<-f.started
	now = now.Add(10 * time.Minute)
	g.Poll(context.Background())
	if f.count("a") != 1 {
		t.Fatalf("a second pass started: %d", f.count("a"))
	}
	close(f.block)
	g.workers.Wait()
	now = now.Add(time.Minute)
	g.Poll(context.Background())
	g.workers.Wait()
	if f.count("a") != 2 {
		t.Fatalf("after the pass: %d", f.count("a"))
	}
}

// The same refusal is tried again every interval, since nothing was sent, but
// is logged once, in a fixed word; a new commit or reason is logged again.
func TestGitAutoDeployLogsARepeatedRefusalOnce(t *testing.T) {
	t.Parallel()
	f := &passes{commit: "abc1234", err: errors.New("dill's own words")}
	now := time.Unix(1_700_000_000, 0)
	var logs []string
	g := newDeployer(t, f, map[string]string{"a": "1m"}, &now, &logs)
	for range 3 {
		g.Poll(context.Background())
		g.workers.Wait()
		now = now.Add(time.Minute)
	}
	if f.count("a") != 3 || len(logs) != 1 || logs[0] != `git auto-deploy: stack "a" at abc1234 not deployed: deploy_refused` {
		t.Fatalf("passes %d, logs %q", f.count("a"), logs)
	}
	f.mu.Lock()
	f.commit, f.err, f.sent = "def5678", nil, true
	f.mu.Unlock()
	g.Poll(context.Background())
	g.workers.Wait()
	if len(logs) != 2 || logs[1] != `git auto-deploy: stack "a" at def5678 deployed` {
		t.Fatalf("logs %q", logs)
	}
}

// run returns once its context ends and the passes in flight finish.
func TestGitAutoDeployStopsWithItsContext(t *testing.T) {
	t.Parallel()
	f := &passes{block: make(chan struct{}), started: make(chan string, 1)}
	now := time.Unix(1_700_000_000, 0)
	var logs []string
	g := newDeployer(t, f, map[string]string{"a": "1m"}, &now, &logs)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); g.Run(ctx) }()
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
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	sentAt := now.Add(-time.Hour)
	final := func(outcome hostdeploy.Outcome, why hostdeploy.Reason) *hostdeploy.Record {
		return &hostdeploy.Record{State: hostdeploy.StateRecorded, Outcome: outcome, Reason: why, SentAt: &sentAt}
	}
	for name, c := range map[string]struct {
		out  AutoDeployResult
		err  error
		want AutoDeployStatus
		ok   bool
	}{
		"refused":       {AutoDeployResult{Commit: "abc1234"}, errors.New("x"), AutoDeployStatus{Commit: "abc1234", State: "refused", Reason: "plan_refused", At: now}, true},
		"pull failed":   {AutoDeployResult{}, ErrGitPull, AutoDeployStatus{State: "refused", Reason: "plan_refused", At: now}, true},
		"off":           {AutoDeployResult{}, ErrAutoDeployOff, AutoDeployStatus{}, false},
		"succeeded":     {AutoDeployResult{Commit: "abc1234", Deploy: hostdeploy.AutomateResult{Sent: true, Record: final(hostdeploy.OutcomeSucceeded, "")}}, nil, AutoDeployStatus{Commit: "abc1234", State: "succeeded", At: now}, true},
		"failed":        {AutoDeployResult{Commit: "abc1234", Deploy: hostdeploy.AutomateResult{Sent: true, Record: final(hostdeploy.OutcomeFailed, "engine_error")}}, nil, AutoDeployStatus{Commit: "abc1234", State: "failed", Reason: "engine_error", At: now}, true},
		"sent, unknown": {AutoDeployResult{Commit: "abc1234", Deploy: hostdeploy.AutomateResult{Sent: true, Record: &hostdeploy.Record{State: hostdeploy.StateSending}}}, context.Canceled, AutoDeployStatus{Commit: "abc1234", State: "unknown", Reason: "plan_refused", At: now}, true},
		"already sent":  {AutoDeployResult{Commit: "abc1234", AlreadySent: true, Sent: final(hostdeploy.OutcomeFailed, "")}, nil, AutoDeployStatus{Commit: "abc1234", State: "failed", Reason: "failed", At: sentAt}, true},
	} {
		got, ok := gitAutoStatus(c.out, c.err, func(error) string { return "plan_refused" }, now)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: %+v %v, want %+v %v", name, got, ok, c.want, c.ok)
		}
	}
}

// The poller hands each pass to the pages, and forgets a stack that turned
// auto-deploy off.
func TestGitAutoDeployNotesEachPassAndForgetsAStackTurnedOff(t *testing.T) {
	t.Parallel()
	f := &passes{commit: "abc1234", err: errors.New("x")}
	now := time.Unix(1_700_000_000, 0)
	var logs []string
	g := newDeployer(t, f, map[string]string{"a": "1m"}, &now, &logs)
	g.Poll(context.Background())
	g.workers.Wait()
	if s := g.deploys.last["a"]; s.State != "refused" || s.Reason != "deploy_refused" || s.Commit != "abc1234" {
		t.Fatalf("noted %+v", g.deploys.last)
	}
	testutil.OK(t, g.deploys.PauseAutoDeploy("a"))
	g.Poll(context.Background())
	if _, ok := g.deploys.last["a"]; ok {
		t.Fatalf("still noted: %+v", g.deploys.last)
	}
}

// A push that arrives while Brine stops adds no pass to the ones waited for.
func TestGitAutoDeployRunNowAfterStopping(t *testing.T) {
	t.Parallel()
	f := &passes{}
	now := time.Unix(1_700_000_000, 0)
	var logs []string
	g := newDeployer(t, f, map[string]string{}, &now, &logs)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var pushes sync.WaitGroup
	for i := range 20 {
		pushes.Go(func() { _, _ = g.Now(context.Background(), store.StackID(fmt.Sprint(i))) })
	}
	g.Run(ctx)
	pushes.Wait()
	if _, err := g.Now(context.Background(), "late"); !errors.Is(err, ErrGitBusy) || f.count("late") != 0 {
		t.Fatalf("a pass after stopping: %d, %v", f.count("late"), err)
	}
}

// A push that could not be deployed at once is pulled on the next tick, however
// long the stack's interval, and again while the stack is still busy.
func TestGitAutoDeployOwesAPush(t *testing.T) {
	t.Parallel()
	f := &passes{}
	now := time.Unix(1_700_000_000, 0)
	var logs []string
	g := newDeployer(t, f, map[string]string{"a": "1h"}, &now, &logs)
	ctx := context.Background()
	step := func(want int, why string) {
		t.Helper()
		now = now.Add(gitAutoDeployTick)
		g.Poll(ctx)
		g.workers.Wait()
		if got := f.count("a"); got != want {
			t.Fatalf("%s: %d passes, want %d", why, got, want)
		}
	}
	step(1, "first poll")
	step(1, "nothing owed")

	// The push's own pass finds the stack busy.
	f.err = ErrGitBusy
	_, _ = g.Now(ctx, "a")
	step(3, "after a busy push")
	step(4, "still busy")
	f.err = nil
	step(5, "free")
	step(5, "settled")

	// The push gives up waiting for a pass that runs.
	f.block, f.started = make(chan struct{}), make(chan string, 2)
	g.Owe("a")
	g.Poll(ctx)
	<-f.started
	gaveUp, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := g.Now(gaveUp, "a"); !errors.Is(err, ErrGitBusy) {
		t.Fatal(err)
	}
	step0 := f.count("a")
	g.Poll(ctx)
	if f.count("a") != step0 {
		t.Fatal("two passes at once")
	}
	close(f.block)
	g.workers.Wait()
	f.block, f.started = nil, nil
	step(step0+1, "after the running pass")
}
