package server

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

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
// refusal sent nothing and is tried again on the next interval, logged once.
type gitAutoDeployer struct {
	web    gitAutoDeployWeb
	stacks interface {
		List() ([]*store.Stack, error)
	}
	now    func() time.Time
	logf   func(string, ...any)
	reason func(error) string
	// localReview is set where this machine is set up for a person's review of
	// every local deploy (--staging-socket): a local stack is then not deployed
	// unattended, as a webhook's deploy is not.
	localReview bool

	mu      sync.Mutex
	due     map[string]time.Time
	logged  map[string]string
	running map[string]bool
	workers sync.WaitGroup
}

type gitAutoDeployWeb interface {
	GitAutoDeploys(*store.Stack) bool
	AutoDeployGit(ctx context.Context, name string) (web.GitAutoDeployResult, error)
}

func newGitAutoDeployer(w *web.Handler, stacks store.StackStore) *gitAutoDeployer {
	return &gitAutoDeployer{
		web: w, stacks: stacks, now: time.Now, logf: log.Printf, reason: func(err error) string { return gitAutoDeployReason(w, err) },
		due: map[string]time.Time{}, logged: map[string]string{}, running: map[string]bool{},
	}
}

// run polls until ctx ends, then waits for passes in flight.
func (g *gitAutoDeployer) run(ctx context.Context) {
	defer g.workers.Wait()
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
		if !g.web.GitAutoDeploys(st) {
			continue
		}
		on[st.Name] = true
		if g.localReview && st.Host == "" {
			g.note(st.Name, "", "not deployed: interactive_review_required")
			continue
		}
		if g.running[st.Name] || now.Before(g.due[st.Name]) || len(g.running) >= gitAutoDeployParallel {
			continue
		}
		g.due[st.Name] = now.Add(gitPollInterval(st.Git))
		g.running[st.Name] = true
		g.workers.Add(1)
		go g.pass(ctx, st.Name)
	}
	// A stack that turned auto-deploy off starts afresh when it turns it on.
	for name := range g.due {
		if !on[name] && !g.running[name] {
			delete(g.due, name)
			delete(g.logged, name)
		}
	}
}

func (g *gitAutoDeployer) pass(ctx context.Context, name string) {
	defer g.workers.Done()
	out, err := g.web.AutoDeployGit(ctx, name)
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.running, name)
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
			msg = "deployed: " + r.Outcome
		}
	default:
		return
	}
	g.note(name, out.Commit, msg)
}

// note logs what a pass did, once while the commit and the words stay the same.
// The caller holds mu.
func (g *gitAutoDeployer) note(name, commit, msg string) {
	key := commit + "\x00" + msg
	if g.logged[name] == key {
		return
	}
	g.logged[name] = key
	if commit == "" {
		commit = "unknown revision"
	}
	g.logf("git auto-deploy: stack %q at %s %s", name, commit, msg)
}

// gitAutoDeployReason names why a pass deployed nothing, in a fixed word as the
// webhook journal does: the pull's, Dill's and the host's own words stay out of
// the log.
func gitAutoDeployReason(w *web.Handler, err error) string {
	switch {
	case errors.Is(err, web.ErrGitPull):
		return "git_pull_failed"
	case errors.Is(err, web.ErrGitRevision):
		return "revision_unavailable"
	case errors.Is(err, web.ErrGitAutoDeployOff):
		return "auto_deploy_off"
	}
	return hostRefusalReason(w, err)
}
