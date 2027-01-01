package deploys

import (
	"cmp"
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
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

// AutoDeployer runs Git auto-deploy on a schedule. Each stack is pulled on its
// interval, at most one pass per stack at a time. A commit is sent once (the
// records say so); a refusal sent nothing and is tried again on the next
// interval, logged once. A push that found the stack busy is owed a pass on the
// next tick.
type AutoDeployer struct {
	deploys *Service
	// tell, when set, hears why a pass was refused before anything was sent, or
	// "" for one that was not.
	tell func(ctx context.Context, id store.StackID, reason string)
	// deploy is Service.AutoDeployGit, which tests stand in for, as for the rest.
	deploy func(ctx context.Context, id store.StackID) (AutoDeployResult, error)
	now    func() time.Time
	logf   func(string, ...any)

	mu      sync.Mutex
	due     map[store.StackID]time.Time
	logged  map[store.StackID]string
	running map[store.StackID]chan struct{} // closed when the pass ends
	owed    map[store.StackID]bool          // a push not yet acted on
	workers sync.WaitGroup
	// stopped is set before workers is waited for; no pass is added after.
	stopped bool
}

// NewAutoDeployer returns the schedule of s, which starts with Run.
func NewAutoDeployer(s *Service, tell func(ctx context.Context, id store.StackID, reason string)) *AutoDeployer {
	g := &AutoDeployer{
		deploys: s, tell: tell, deploy: s.AutoDeployGit, now: time.Now, logf: log.Printf,
		due: map[store.StackID]time.Time{}, logged: map[store.StackID]string{}, running: map[store.StackID]chan struct{}{}, owed: map[store.StackID]bool{},
	}
	s.auto = g
	return g
}

// Owe has the next tick pull the stack, or the first one after a running pass.
func (g *AutoDeployer) Owe(id store.StackID) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.owed[id] = true
}

// foundBusy reports whether a pass deployed nothing because the stack was busy.
func (g *AutoDeployer) foundBusy(out AutoDeployResult, err error) bool {
	if r := out.Deploy.Record; r != nil && r.Outcome == hostdeploy.OutcomeDeclined && r.Reason == "stack_busy" {
		return true
	}
	return err != nil && g.deploys.Reason(err) == "stack_busy"
}

// Run polls until ctx ends, then waits for passes in flight.
func (g *AutoDeployer) Run(ctx context.Context) {
	defer func() {
		g.mu.Lock()
		g.stopped = true
		g.mu.Unlock()
		g.workers.Wait()
	}()
	ticker := time.NewTicker(gitAutoDeployTick)
	defer ticker.Stop()
	for {
		g.Poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Poll starts a pass for each stack that is due.
func (g *AutoDeployer) Poll(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	stacks, err := g.deploys.stacks.List()
	if err != nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	on := map[store.StackID]bool{}
	for _, st := range stacks {
		if !g.deploys.AutoDeploys(st) {
			continue
		}
		on[st.ID] = true
		owed := g.owed[st.ID]
		if g.running[st.ID] != nil || !owed && now.Before(g.due[st.ID]) || len(g.running) >= gitAutoDeployParallel {
			continue
		}
		delete(g.owed, st.ID)
		g.due[st.ID] = now.Add(gitPollInterval(st.Git))
		g.running[st.ID] = make(chan struct{})
		g.workers.Go(func() {
			out, err := g.pass(ctx, st.ID)
			if owed && g.foundBusy(out, err) {
				g.Owe(st.ID)
			}
		})
	}
	// A stack that turned auto-deploy off, or is gone, starts afresh when it
	// turns it on, and its pages show no earlier pass.
	gone := map[store.StackID]bool{}
	for id := range g.due {
		gone[id] = true
	}
	for id := range g.logged {
		gone[id] = true
	}
	for id := range g.owed {
		gone[id] = true
	}
	for id := range gone {
		if !on[id] && g.running[id] == nil {
			delete(g.due, id)
			delete(g.logged, id)
			delete(g.owed, id)
			g.deploys.NoteAutoDeploy(id, AutoDeployStatus{})
		}
	}
}

// pass runs one stack's auto-deploy; the caller marked it running, and counts it
// in workers until it has also noted a push that is still owed.
func (g *AutoDeployer) pass(ctx context.Context, id store.StackID) (out AutoDeployResult, err error) {
	out, err = g.deploy(ctx, id)
	// Told once the lock is free: it reads the stack and writes the store.
	defer func() {
		// What waits has not passed yet.
		if g.tell == nil || ctx.Err() != nil || errors.Is(err, ErrAutoDeployOff) || errors.Is(err, ErrMaintained) || out.Held != nil {
			return
		}
		reason := ""
		if err != nil && !out.Deploy.Sent {
			reason = g.deploys.Reason(err)
		}
		g.tell(ctx, id, reason)
	}()
	g.mu.Lock()
	defer g.mu.Unlock()
	close(g.running[id])
	delete(g.running, id)
	if status, ok := gitAutoStatus(out, err, g.deploys.Reason, g.now()); ok {
		g.deploys.NoteAutoDeploy(id, status)
	}
	var msg string
	switch {
	case err != nil:
		msg = "not deployed: " + g.deploys.Reason(err)
		if out.Deploy.Sent {
			msg = "sent, and the result is not known here: " + g.deploys.Reason(err)
		}
	case out.Deploy.Sent:
		msg = "deployed"
		if r := out.Deploy.Record; r != nil && r.Outcome != "" {
			msg = "deployed: " + string(r.Outcome)
		}
	default:
		return
	}
	g.note(id, out.Commit, msg)
	return
}

// note logs what a pass did, once while the commit and the words stay the same.
// The caller holds mu.
func (g *AutoDeployer) note(id store.StackID, commit, msg string) {
	key := commit + "\x00" + msg
	if g.logged[id] == key {
		return
	}
	g.logged[id] = key
	if commit == "" {
		commit = "unknown revision"
	}
	name := string(id) // of one that cannot be read
	if st, err := g.deploys.stacks.Get(id); err == nil {
		name = st.Name
	}
	g.logf("git auto-deploy: stack %q at %s %s", name, commit, msg)
}

// gitAutoStatus is what a pass came to, for the stack's pages, and whether there
// is anything to show. A refusal and a pull that failed sent nothing; a deploy
// that was sent, now or by an earlier pass or a person, is read from its record,
// unless another commit was deployed after it.
func gitAutoStatus(out AutoDeployResult, err error, reason func(error) string, now time.Time) (AutoDeployStatus, bool) {
	switch {
	case errors.Is(err, ErrAutoDeployOff):
		return AutoDeployStatus{}, false
	case errors.Is(err, ErrMaintained):
		return AutoDeployStatus{State: "maintenance", At: now}, true
	case out.Held != nil:
		st := AutoDeployStatus{Commit: out.Commit, State: "waits", Job: out.Held.Job(), At: now}
		if out.Held.NotNow {
			st.Reason = webhooks.ReasonNotNow
		}
		return st, true
	case out.Cancelled:
		return AutoDeployStatus{Commit: out.Commit, State: "refused", Reason: hostdeploy.WaitCancelled, At: now}, true
	case out.Waiting || errors.Is(err, hostdeploy.ErrNeedsApproval):
		return AutoDeployStatus{Commit: out.Commit, State: "waiting", At: now}, true
	case err != nil && !out.Deploy.Sent:
		return AutoDeployStatus{Commit: out.Commit, State: "refused", Reason: reason(err), At: now}, true
	case out.Deploy.Sent:
		s := recordStatus(out.Deploy.Record)
		if err != nil && s.State == "unknown" {
			s.Reason = reason(err)
		}
		s.Commit, s.At = out.Commit, now
		return s, true
	case out.Sent != nil && out.Since != nil:
		return AutoDeployStatus{Commit: out.Commit, State: "superseded", Last: out.Since.Revision, At: out.Since.Sent()}, true
	case out.Sent != nil:
		s := recordStatus(out.Sent)
		s.Commit, s.At = out.Commit, now
		if out.Sent.SentAt != nil {
			s.At = *out.Sent.SentAt
		}
		return s, true
	}
	return AutoDeployStatus{}, false
}

// recordStatus reads a sent deploy's outcome from its record.
func recordStatus(r *hostdeploy.Record) AutoDeployStatus {
	switch {
	case r == nil || !r.Final():
		return AutoDeployStatus{State: "unknown"}
	case r.Outcome == hostdeploy.OutcomeSucceeded:
		return AutoDeployStatus{State: "succeeded"}
	}
	reason := cmp.Or(string(r.Reason), string(r.Outcome))
	if r.RollbackState() == hostdeploy.RolledBack {
		reason = "rolled_back"
	}
	return AutoDeployStatus{State: "failed", Reason: reason}
}

// Now is a pass outside the schedule. It waits for one already running for
// the stack, whose pull may be older than what was pushed.
func (g *AutoDeployer) Now(ctx context.Context, id store.StackID) (AutoDeployResult, error) {
	for {
		g.mu.Lock()
		if g.stopped {
			g.mu.Unlock()
			return AutoDeployResult{}, ErrGitBusy
		}
		busy := g.running[id]
		if busy == nil {
			g.running[id] = make(chan struct{})
			g.workers.Add(1)
			defer g.workers.Done()
			delete(g.owed, id)
			g.mu.Unlock()
			out, err := g.pass(ctx, id)
			if g.foundBusy(out, err) {
				g.Owe(id)
			}
			return out, err
		}
		g.mu.Unlock()
		select {
		case <-busy:
		case <-ctx.Done():
			g.Owe(id)
			return AutoDeployResult{}, ErrGitBusy
		}
	}
}
