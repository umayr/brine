package deploys

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// ErrPauseAutoDeploy means Git auto-deploy could not be turned off, so the go
// back that asked for it was not sent.
var ErrPauseAutoDeploy = hostdeploy.NamedForAPI("auto_deploy_not_paused", errors.New("Git auto-deploy could not be paused"))

// PauseAutoDeploy turns Git auto-deploy off.
func (s *Service) PauseAutoDeploy(id store.StackID) error {
	stack, err := s.stacks.Get(id)
	if err == nil && stack.Git == nil {
		err = errors.New("the stack is not Git-backed")
	}
	if err == nil {
		src := *stack.Git
		src.AutoDeploy = false
		err = s.stacks.UpdateGitSource(id, &src)
	}
	if err != nil {
		log.Printf("stack %s: auto-deploy could not be paused: %v", s.stacks.Label(id), err)
		return ErrPauseAutoDeploy
	}
	s.wakeWaits() // what waits for it is dropped
	return nil
}

// AutoDeploys reports whether a stack takes part in Git auto-deploy: a Git
// stack with auto-deploy on that deploys through an agent, Brine's own or a
// paired host's.
func (s *Service) AutoDeploys(stack *store.Stack) bool {
	if stack == nil || stack.Git == nil || !stack.Git.AutoDeploy {
		return false
	}
	_, ok := s.Host(stack)
	return ok
}

// ErrAutoDeployOff means the stack has no Git auto-deploy to run: it is not a
// Git stack, auto-deploy is off, or it does not deploy through an agent (a local
// stack while local deploys are off).
var ErrAutoDeployOff = hostdeploy.Named("auto_deploy_off", hostdeploy.NewNotSent("Git auto-deploy does not run for this stack"))

// ErrMaintained means Stop all stopped the stack, so nothing was pulled or
// deployed.
var ErrMaintained = hostdeploy.Named(webhooks.ReasonMaintenance, hostdeploy.NewNotSent("the stack is stopped for maintenance"))

// ErrGitPull means the checkout could not be pulled, so nothing was deployed.
// The pull's own words go to the stack's Git status, as a person's pull does.
var ErrGitPull = hostdeploy.Named("git_pull_failed", hostdeploy.NewNotSent("the checkout could not be pulled"))

// ErrGitBusy means something else held the stack's lock for as long as a
// pass waits, so nothing was pulled or deployed.
var ErrGitBusy = hostdeploy.Named("stack_busy", errors.New("the stack stayed busy"))

// ErrGitRevision means the checkout's revision could not be read after the pull,
// so nothing was deployed.
var ErrGitRevision = hostdeploy.Named("revision_unavailable", hostdeploy.NewNotSent("the checkout's revision is unavailable"))

// AutoDeployResult is what one Git auto-deploy pass did.
type AutoDeployResult struct {
	// Waiting is set when the commit's plan is already waiting for approval.
	Waiting bool
	// Held is set while the commit waits for runs of jobs, and Cancelled once
	// someone cancelled that wait.
	Held      *Held
	Cancelled bool
	// Commit is the checkout's revision after the pull.
	Commit string
	// AlreadySent means a deploy of Commit was already sent to the stack's host,
	// by a person or by an earlier pass, so nothing was planned. Sent is that
	// deploy's record.
	AlreadySent bool
	Sent        *hostdeploy.Record
	// Since is set beside Sent when another commit was deployed after it, by a
	// go back or a person, so that Sent does not say what runs. Commit then
	// waits for a person, who can turn auto-deploy off and on again.
	Since  *hostdeploy.Record
	Deploy hostdeploy.AutomateResult
}

// AutoDeployStatus is what the last Git auto-deploy pass of a stack came to.
// It is kept in memory, not derived from the records: a refusal sends nothing
// and leaves no record. The first pass after Brine starts fills it again, from
// the deploy's record when the commit was already sent.
type AutoDeployStatus struct {
	// Commit is the checkout's revision; empty when the pull failed.
	Commit string
	// State is succeeded, failed, refused (nothing was sent), maintenance (Stop
	// all stopped the stack), waiting (planned,
	// for a person to approve), waits (for runs of jobs), unknown (sent, with no
	// final outcome) or superseded (sent, but another commit was deployed since).
	State string
	// Job is the job waited for where State is waits.
	Job string
	// Last is the revision deployed last where State is superseded, empty when
	// its record names none.
	Last string
	// Reason is a fixed word: why it was refused, or Dill's reason for a
	// failure.
	Reason string
	At     time.Time
}

// GitActor names a Git auto-deploy in a record's actor, followed by
// the commit it deployed.
const GitActor = "git: "

// NoteAutoDeploy keeps the last pass of a stack; an empty State forgets it.
func (s *Service) NoteAutoDeploy(id store.StackID, last AutoDeployStatus) {
	s.lastMu.Lock()
	defer s.lastMu.Unlock()
	if last.State == "" {
		delete(s.last, id)
		return
	}
	s.last[id] = last
}

// LastAutoDeploy is the last pass while Git auto-deploy runs for the stack, else
// nil.
func (s *Service) LastAutoDeploy(stack *store.Stack) *AutoDeployStatus {
	if !s.AutoDeploys(stack) {
		return nil
	}
	s.lastMu.Lock()
	defer s.lastMu.Unlock()
	if last, ok := s.last[stack.ID]; ok {
		return &last
	}
	return nil
}

// AutoDeployGit pulls a Git stack with auto-deploy on and, when the checkout is
// at a commit no deploy was sent for, deploys it unattended through the stack's
// agent, as a webhook's deploy does. A pull that fails, a revision that cannot
// be read, or records that cannot be read deploy nothing. Automate's refusals
// hold: no take-over, no deploy without a readable recipe, nothing while an
// earlier request is unresolved. A refusal sent nothing, so the next pass tries
// the same commit again.
func (s *Service) AutoDeployGit(ctx context.Context, id store.StackID) (AutoDeployResult, error) {
	var out AutoDeployResult
	stack, err := s.stacks.Get(id)
	if err != nil {
		return out, err
	}
	if !s.AutoDeploys(stack) {
		return out, ErrAutoDeployOff
	}
	// Before anything is pulled. It is not a failure: the move turns it off.
	if err := s.Requests.NotMoving(ctx, id); err != nil {
		return out, fmt.Errorf("%w: %w", ErrAutoDeployOff, err)
	}
	// The checkout stays as it is too, for Bring back.
	if s.maintained(stack) {
		return out, ErrMaintained
	}
	host, _ := s.Host(stack)
	repo, err := s.stacks.RepoDir(id)
	if err != nil {
		return out, fmt.Errorf("%w: %v", ErrSource, err)
	}
	// Bounded as the pages' pull is: 30s to take the lock, the deploy timeout to
	// pull. The lock is held until the deploy's plan has read the source, so the
	// commit the record names is the one sent: a person's pull or push waits.
	lockCtx, cancelLock := context.WithTimeout(ctx, 30*time.Second)
	defer cancelLock()
	lock, err := s.Lock(lockCtx, stack.ID)
	if err != nil {
		return out, fmt.Errorf("%w: %v", ErrGitBusy, err)
	}
	unlock := sync.OnceFunc(lock)
	defer unlock()
	// A repository's copy pulls from the local checkout, which would look up to
	// date while the repository cannot be fetched.
	if from := stack.Git.Repository; from != "" && s.repos != nil {
		if repo, err := s.repos.Get(from); err != nil || repo.SyncError != "" {
			return out, fmt.Errorf("%w: its repository is not synchronised", ErrGitPull)
		}
	}
	pullCtx, cancelPull := s.bounded(ctx)
	_, out.Commit, err = git.PullAndRecord(pullCtx, s.git, s.stacks, id, repo, stack.Git)
	cancelPull()
	if err != nil {
		return out, fmt.Errorf("%w: %w", ErrGitPull, err)
	}
	if out.Commit == "" {
		return out, ErrGitRevision
	}
	if out.Sent, out.Since, err = s.gitCommitSent(stack, host, out.Commit); err != nil || out.Sent != nil {
		out.AlreadySent = out.Sent != nil
		return out, err
	}
	// What waits for a job is made again when its runs end, not at every poll.
	held, err := s.held.get(id)
	if err != nil {
		return out, err
	}
	if held.Skip == out.Commit {
		out.Cancelled = true
		return out, nil
	}
	if w := held.Deploy; w != nil && w.Commit == out.Commit && w.Host == host {
		out.Held = w
		return out, nil
	}
	// One plan waits for each commit, and is not planned again, which would
	// upload and ask the host. A person's waiting plan holds nothing up.
	waiting, err := s.Requests.WaitingPlans(id)
	if err != nil {
		return out, err
	}
	if slices.ContainsFunc(waiting, func(w *hostdeploy.Record) bool {
		return w.PlannedBy == hostdeploy.AutomaticPlanner && w.Host == host && stack.AtCommit(w.Revision, out.Commit)
	}) {
		out.Waiting = true
		return out, nil
	}
	// A deploy on this machine is not cancelled when Brine stops: Brine waits
	// for it, so the pass waits too and notes the deploy's outcome, within the
	// deploy timeout. Nothing new starts once Brine is stopping.
	if err := ctx.Err(); err != nil {
		return out, err
	}
	deployCtx := ctx
	if stack.Host == "" {
		var cancel context.CancelFunc
		deployCtx, cancel = s.bounded(context.WithoutCancel(ctx))
		defer cancel()
	}
	// before runs once the plan is made and before anything is applied.
	out.Deploy, err = s.Unattended(deployCtx, id, GitActor+out.Commit, func() error {
		unlock()
		// A go back may have paused auto-deploy while this was being planned.
		now, err := s.stacks.Get(id)
		switch {
		case err != nil || !s.AutoDeploys(now):
			return ErrAutoDeployOff
		case s.maintained(now): // and so may Stop all have
			return ErrMaintained
		}
		return nil
	})
	if refused := hostdeploy.HeldBy(out.Deploy, err); refused != nil {
		h := Held{Kind: HeldGit, Host: host, Action: "deploy", For: GitActor + out.Commit, Commit: out.Commit}.Over(refused)
		if err := s.HoldWork(ctx, stack, h); err != nil {
			return out, err
		}
		out.Held, out.Deploy = &h, hostdeploy.AutomateResult{}
		return out, nil
	}
	return out, err
}

// gitPass is a pass of Git auto-deploy outside its schedule.
func (s *Service) gitPass(ctx context.Context, id store.StackID) (AutoDeployResult, error) {
	if s.auto != nil {
		return s.auto.Now(ctx, id)
	}
	return s.AutoDeployGit(ctx, id)
}

// bounded ends with the deploy timeout, where there is one.
func (s *Service) bounded(ctx context.Context) (context.Context, context.CancelFunc) {
	if s.timeout > 0 {
		return context.WithTimeout(ctx, s.timeout)
	}
	return context.WithCancel(ctx)
}

// gitCommitTries is how often Brine sends one commit that the host keeps
// declining for a passing reason.
const gitCommitTries = 3

// gitCommitSent is the newest deploy of commit sent to host for the stack, when
// that commit is not to be sent again, and nil otherwise. A commit is sent once:
// the next deploy waits for a new commit or a person. The exception is one
// auto-deploy sent itself that the host declined, so changed nothing, for a
// passing reason every time, fewer than gitCommitTries times.
//
// since is the newest deploy of another commit after it, unless that one left
// the containers as they were. Turning auto-deploy on after since has commit
// sent as one that is new: what was sent before since no longer counts.
func (s *Service) gitCommitSent(stack *store.Stack, host, commit string) (sent, since *hostdeploy.Record, err error) {
	records, err := s.Records(stack.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", hostdeploy.ErrUnreadable, err)
	}
	var newest *hostdeploy.Record
	tries, again := 0, true
	for _, r := range records { // newest first
		if r.Host != host || !hostdeploy.IsDeploy(r.ActionName()) || r.SentAt == nil {
			continue
		}
		// What automatic work was told not now changed nothing, and is sent
		// again.
		if r.PlannedBy == hostdeploy.AutomaticPlanner && r.NotNowDeclined() != nil {
			continue
		}
		if !stack.AtCommit(r.Revision, commit) {
			if r.LeftNoChange() {
				continue
			}
			if on := stack.Git.AutoDeployOn; on != nil && r.Sent().Before(*on) {
				break
			}
			if newest == nil && since == nil {
				since = r
			}
			continue
		}
		if newest == nil {
			newest = r
		}
		tries++
		again = again && strings.HasPrefix(r.Actor, GitActor) && declinedInPassing(r)
	}
	if again && tries < gitCommitTries {
		return nil, nil, nil
	}
	return newest, since, nil
}

// TurnsOnWith reports whether turning auto-deploy on now would deploy commit,
// which the stack's checkout is at. It says no when it cannot tell.
func (s *Service) TurnsOnWith(stack *store.Stack, commit string) bool {
	if stack.Git == nil || stack.Git.AutoDeploy || commit == "" {
		return false
	}
	host, ok := s.Host(stack)
	if !ok {
		return false
	}
	if open, err := s.Requests.Store.UnresolvedSince(stack.ID, stack.CreatedAt); err != nil || open != nil {
		return false
	}
	now, src, on := time.Now(), *stack.Git, *stack
	src.AutoDeploy, src.AutoDeployOn = true, &now
	on.Git = &src
	sent, _, err := s.gitCommitSent(&on, host, commit)
	return err == nil && sent == nil
}

// declinedInPassing reports whether the host declined the request, so changed
// nothing, for a reason that can go away by itself. An unknown outcome, a failed
// check or snapshot, a refused login, a take-over and unknown data never do.
func declinedInPassing(r *hostdeploy.Record) bool {
	if r.Outcome != hostdeploy.OutcomeDeclined {
		return false
	}
	switch r.Reason {
	case "stack_busy", "engine_unavailable", "state_unavailable", "interrupted", "review_changed":
		return true
	case "image_unavailable":
		return pullTimedOut(hostdeploy.ResultOf(r))
	}
	return false
}

// pullTimedOut reports whether a pull that failed did so only for want of time.
// Dill has no reason of its own for it, so the engine's words are read, and any
// doubt is a no: a missing image or a refused login stays as it is.
func pullTimedOut(res *agentapi.DeployResult) bool {
	words := res.GetDetail()
	for _, step := range res.GetResources() {
		words += "\n" + step.GetDetail()
	}
	words = strings.ToLower(words)
	for _, refused := range []string{"unauthorized", "denied", "authentication", "not found", "manifest unknown"} {
		if strings.Contains(words, refused) {
			return false
		}
	}
	for _, late := range []string{"i/o timeout", "tls handshake timeout", "client.timeout exceeded", "context deadline exceeded",
		"timeout awaiting response headers"} {
		if strings.Contains(words, late) {
			return true
		}
	}
	return false
}
