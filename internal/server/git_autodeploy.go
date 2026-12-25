package server

import (
	"cmp"
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/internal/deploys"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
)

const (
	gitAutoDeployTick     = 30 * time.Second
	gitPollDefault        = 5 * time.Minute
	gitPollMinimum        = time.Minute
	gitAutoDeployParallel = 4
)

// gitPollInterval is how often a stack's checkout is pulled: its saved interval,
// 5m when that is empty or not a duration, and never more often than a minute.
func gitPollInterval(src *store.GitSource) time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(src.PollInterval))
	if err != nil || d <= 0 {
		return gitPollDefault
	}
	return max(d, gitPollMinimum)
}

// gitAutoDeployer runs Git auto-deploy for stacks that deploy through an agent,
// Brine's own or a paired host's. Each stack is pulled on its interval, at most
// one pass per stack at a time. A commit is sent once (the records say so); a
// refusal sent nothing and is tried again on the next interval, logged once. A
// push that found the stack busy is owed a pass on the next tick.
type gitAutoDeployer struct {
	web    gitAutoDeployWeb
	stacks interface {
		List() ([]*store.Stack, error)
	}
	now     func() time.Time
	logf    func(string, ...any)
	reason  func(error) string
	mu      sync.Mutex
	due     map[string]time.Time
	logged  map[string]string
	running map[string]chan struct{} // closed when the pass ends
	owed    map[string]bool          // a push not yet acted on
	// tell, when set, hears why a pass was refused before anything was sent,
	// or "" for one that was not.
	tell    func(ctx context.Context, name, reason string)
	workers sync.WaitGroup
	// stopped is set before workers is waited for; no pass is added after.
	stopped bool
}

type gitAutoDeployWeb interface {
	AutoDeploys(*store.Stack) bool
	AutoDeployGit(ctx context.Context, name string) (web.GitAutoDeployResult, error)
	NoteGitAutoDeploy(name string, s web.GitAutoDeployStatus)
}

func newGitAutoDeployer(w *web.Handler, s *deploys.Service, stacks store.StackStore) *gitAutoDeployer {
	return &gitAutoDeployer{
		web: struct {
			*web.Handler
			*deploys.Service
		}{w, s}, stacks: stacks, now: time.Now, logf: log.Printf, reason: func(err error) string { return gitAutoDeployReason(s, err) },
		due: map[string]time.Time{}, logged: map[string]string{}, running: map[string]chan struct{}{}, owed: map[string]bool{},
	}
}

// owe has the next tick pull the stack, or the first one after a running pass.
func (g *gitAutoDeployer) owe(name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.owed[name] = true
}

// foundBusy reports whether a pass deployed nothing because the stack was busy.
func (g *gitAutoDeployer) foundBusy(out web.GitAutoDeployResult, err error) bool {
	if r := out.Deploy.Record; r != nil && r.Outcome == hostdeploy.OutcomeDeclined && r.Reason == "stack_busy" {
		return true
	}
	return err != nil && g.reason(err) == "stack_busy"
}

// run polls until ctx ends, then waits for passes in flight.
func (g *gitAutoDeployer) run(ctx context.Context) {
	defer func() {
		g.mu.Lock()
		g.stopped = true
		g.mu.Unlock()
		g.workers.Wait()
	}()
	ticker := time.NewTicker(gitAutoDeployTick)
	defer ticker.Stop()
	for {
		g.poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// poll starts a pass for each stack that is due.
func (g *gitAutoDeployer) poll(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	stacks, err := g.stacks.List()
	if err != nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	on := map[string]bool{}
	for _, st := range stacks {
		if !g.web.AutoDeploys(st) {
			continue
		}
		on[st.Name] = true
		owed := g.owed[st.Name]
		if g.running[st.Name] != nil || !owed && now.Before(g.due[st.Name]) || len(g.running) >= gitAutoDeployParallel {
			continue
		}
		delete(g.owed, st.Name)
		g.due[st.Name] = now.Add(gitPollInterval(st.Git))
		g.running[st.Name] = make(chan struct{})
		g.workers.Add(1)
		go func() {
			out, err := g.pass(ctx, st.Name)
			if owed && g.foundBusy(out, err) {
				g.owe(st.Name)
			}
		}()
	}
	// A stack that turned auto-deploy off, or is gone, starts afresh when it
	// turns it on, and its pages show no earlier pass.
	gone := map[string]bool{}
	for name := range g.due {
		gone[name] = true
	}
	for name := range g.logged {
		gone[name] = true
	}
	for name := range g.owed {
		gone[name] = true
	}
	for name := range gone {
		if !on[name] && g.running[name] == nil {
			delete(g.due, name)
			delete(g.logged, name)
			delete(g.owed, name)
			g.web.NoteGitAutoDeploy(name, web.GitAutoDeployStatus{})
		}
	}
}

// pass runs one stack's auto-deploy; the caller marked it running.
func (g *gitAutoDeployer) pass(ctx context.Context, name string) (out web.GitAutoDeployResult, err error) {
	defer g.workers.Done()
	out, err = g.web.AutoDeployGit(ctx, name)
	// Told once the lock is free: it reads the stack and writes the store.
	defer func() {
		if g.tell == nil || ctx.Err() != nil || errors.Is(err, web.ErrGitAutoDeployOff) {
			return
		}
		reason := ""
		if err != nil && !out.Deploy.Sent {
			reason = g.reason(err)
		}
		g.tell(ctx, name, reason)
	}()
	g.mu.Lock()
	defer g.mu.Unlock()
	close(g.running[name])
	delete(g.running, name)
	if status, ok := gitAutoStatus(out, err, g.reason, g.now()); ok {
		g.web.NoteGitAutoDeploy(name, status)
	}
	var msg string
	switch {
	case err != nil:
		msg = "not deployed: " + g.reason(err)
		if out.Deploy.Sent {
			msg = "sent, and the result is not known here: " + g.reason(err)
		}
	case out.Deploy.Sent:
		msg = "deployed"
		if r := out.Deploy.Record; r != nil && r.Outcome != "" {
			msg = "deployed: " + string(r.Outcome)
		}
	default:
		return
	}
	g.note(name, out.Commit, msg)
	return
}

// note logs what a pass did, once while the commit and the words stay the same,
// and reports whether it did. The caller holds mu.
func (g *gitAutoDeployer) note(name, commit, msg string) bool {
	key := commit + "\x00" + msg
	if g.logged[name] == key {
		return false
	}
	g.logged[name] = key
	if commit == "" {
		commit = "unknown revision"
	}
	g.logf("git auto-deploy: stack %q at %s %s", name, commit, msg)
	return true
}

// gitAutoStatus is what a pass came to, for the stack's pages, and whether there
// is anything to show. A refusal and a pull that failed sent nothing; a deploy
// that was sent, now or by an earlier pass or a person, is read from its record.
func gitAutoStatus(out web.GitAutoDeployResult, err error, reason func(error) string, now time.Time) (web.GitAutoDeployStatus, bool) {
	switch {
	case errors.Is(err, web.ErrGitAutoDeployOff):
		return web.GitAutoDeployStatus{}, false
	case out.Waiting || errors.Is(err, hostdeploy.ErrNeedsApproval):
		return web.GitAutoDeployStatus{Commit: out.Commit, State: "waiting", At: now}, true
	case err != nil && !out.Deploy.Sent:
		return web.GitAutoDeployStatus{Commit: out.Commit, State: "refused", Reason: reason(err), At: now}, true
	case out.Deploy.Sent:
		s := recordStatus(out.Deploy.Record)
		if err != nil && s.State == "unknown" {
			s.Reason = reason(err)
		}
		s.Commit, s.At = out.Commit, now
		return s, true
	case out.Sent != nil:
		s := recordStatus(out.Sent)
		s.Commit, s.At = out.Commit, now
		if out.Sent.SentAt != nil {
			s.At = *out.Sent.SentAt
		}
		return s, true
	}
	return web.GitAutoDeployStatus{}, false
}

// recordStatus reads a sent deploy's outcome from its record.
func recordStatus(r *hostdeploy.Record) web.GitAutoDeployStatus {
	switch {
	case r == nil || !r.Final():
		return web.GitAutoDeployStatus{State: "unknown"}
	case r.Outcome == hostdeploy.OutcomeSucceeded:
		return web.GitAutoDeployStatus{State: "succeeded"}
	}
	reason := cmp.Or(string(r.Reason), string(r.Outcome))
	if r.RollbackState() == hostdeploy.RolledBack {
		reason = "rolled_back"
	}
	return web.GitAutoDeployStatus{State: "failed", Reason: reason}
}

// gitAutoDeployReason names why a pass deployed nothing, in a fixed word as the
// webhook journal does: the pull's, Dill's and the host's own words stay out of
// the log.
func gitAutoDeployReason(s *deploys.Service, err error) string {
	held, _ := hostdeploy.HeldReason(err)
	switch {
	case held != "":
		return held
	case errors.Is(err, web.ErrGitStackBusy):
		return "stack_busy"
	case errors.Is(err, gitpkg.ErrSignIn):
		return "git_sign_in_failed"
	case errors.Is(err, gitpkg.ErrDiverged):
		return "git_history_rewritten"
	case errors.Is(err, gitpkg.ErrBranchChanged):
		return "git_branch_changed"
	case errors.Is(err, gitpkg.ErrNoBranch):
		return "git_branch_missing"
	case errors.Is(err, web.ErrGitPull):
		return "git_pull_failed"
	case errors.Is(err, web.ErrGitRevision):
		return "revision_unavailable"
	case errors.Is(err, web.ErrGitAutoDeployOff):
		return "auto_deploy_off"
	}
	return hostRefusalReason(s, err)
}
