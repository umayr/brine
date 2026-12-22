package web

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// GitAutoDeployActor names a Git auto-deploy in a record's actor, followed by
// the commit it deployed.
const GitAutoDeployActor = "git: "

// ErrGitAutoDeployOff means the stack has no Git auto-deploy to run: it is not a
// Git stack, auto-deploy is off, its Git policy belongs to the remote path, or it
// does not deploy through an agent (a local stack while local deploys are off).
var ErrGitAutoDeployOff = errors.New("Git auto-deploy does not run for this stack")

// ErrGitPull means the checkout could not be pulled, so nothing was deployed.
// The pull's own words go to the stack's Git status, as a person's pull does.
var ErrGitPull = errors.New("the checkout could not be pulled")

// ErrGitRevision means the checkout's revision could not be read after the pull,
// so nothing was deployed.
var ErrGitRevision = errors.New("the checkout's revision is unavailable")

// GitAutoDeployResult is what one Git auto-deploy pass did.
type GitAutoDeployResult struct {
	// Commit is the checkout's revision after the pull.
	Commit string
	// AlreadySent means a deploy of Commit was already sent to the stack's host,
	// by a person or by an earlier pass, so nothing was planned. Sent is that
	// deploy's record.
	AlreadySent bool
	Sent        *hostdeploy.Record
	Deploy      hostdeploy.AutomateResult
}

// GitAutoDeployStatus is what the last Git auto-deploy pass of a stack came to.
// It is kept in memory, not derived from the records: a refusal sends nothing
// and leaves no record. The first pass after Brine starts fills it again, from
// the deploy's record when the commit was already sent.
type GitAutoDeployStatus struct {
	// Commit is the checkout's revision; empty when the pull failed.
	Commit string
	// State is succeeded, failed, refused (nothing was sent) or unknown (sent,
	// with no final outcome).
	State string
	// Reason is a fixed word: why it was refused, or Dill's reason for a
	// failure.
	Reason string
	At     time.Time
}

// Label and Tone are the state in the pages' words.
func (s GitAutoDeployStatus) Label() string {
	switch s.State {
	case "succeeded":
		return "Succeeded"
	case "failed":
		return "Failed"
	case "refused":
		return "Refused"
	}
	return "Unknown"
}

func (s GitAutoDeployStatus) Tone() string {
	switch s.State {
	case "succeeded":
		return "ok"
	case "failed":
		return "err"
	case "refused":
		return "warn"
	}
	return "unknown"
}

// NoteGitAutoDeploy keeps the last pass of a stack; an empty State forgets it.
func (h *Handler) NoteGitAutoDeploy(name string, s GitAutoDeployStatus) {
	h.gitAutoMu.Lock()
	defer h.gitAutoMu.Unlock()
	if s.State == "" {
		delete(h.gitAuto, name)
		return
	}
	if h.gitAuto == nil {
		h.gitAuto = map[string]GitAutoDeployStatus{}
	}
	h.gitAuto[name] = s
}

// GitAutoDeployStatusOf is the last pass noted for a stack.
func (h *Handler) GitAutoDeployStatusOf(name string) (GitAutoDeployStatus, bool) {
	h.gitAutoMu.Lock()
	defer h.gitAutoMu.Unlock()
	s, ok := h.gitAuto[name]
	return s, ok
}

// gitAutoStatusFor is what the stack's pages show: the last pass while Git
// auto-deploy runs for the stack, else nothing.
func (h *Handler) gitAutoStatusFor(stack *store.Stack) *GitAutoDeployStatus {
	if !h.GitAutoDeploys(stack) {
		return nil
	}
	if s, ok := h.GitAutoDeployStatusOf(stack.Name); ok {
		return &s
	}
	return nil
}

// GitAutoDeploys reports whether a stack takes part in Git auto-deploy: a Git
// stack with auto-deploy on that deploys through an agent, Brine's own or a
// paired host's. The remote path's Git policy keeps its own poller.
func (h *Handler) GitAutoDeploys(stack *store.Stack) bool {
	if stack == nil || stack.Git == nil || !stack.Git.AutoDeploy || stack.RemoteGit != nil {
		return false
	}
	_, deploys := h.deployHost(stack)
	return deploys
}

// AutoDeployGit pulls a Git stack with auto-deploy on and, when the checkout is
// at a commit no deploy was sent for, deploys it unattended through the stack's
// agent, as a webhook's deploy does. A pull that fails, a revision that cannot
// be read, or records that cannot be read deploy nothing. Automate's refusals
// hold: no take-over, no deploy without a readable recipe, nothing while an
// earlier request is unresolved. A refusal sent nothing, so the next pass tries
// the same commit again.
func (h *Handler) AutoDeployGit(ctx context.Context, name string) (GitAutoDeployResult, error) {
	var out GitAutoDeployResult
	stack, err := h.store.Get(name)
	if err != nil {
		return out, err
	}
	if !h.GitAutoDeploys(stack) || h.git == nil {
		return out, ErrGitAutoDeployOff
	}
	host, _ := h.deployHost(stack)
	repo, err := h.store.RepoDir(name)
	if err != nil {
		return out, fmt.Errorf("%w: %v", ErrHostSource, err)
	}
	// Bounded as the pages' pull is: 30s to take the lock, the deploy timeout to
	// pull. The lock is held until the deploy's plan has read the source, so the
	// commit the record names is the one sent: a person's pull or push waits.
	lockCtx, cancelLock := context.WithTimeout(ctx, 30*time.Second)
	defer cancelLock()
	lock, err := h.lockStack(lockCtx, name)
	if err != nil {
		return out, fmt.Errorf("%w: %v", ErrGitPull, err)
	}
	var once sync.Once
	unlock := func() { once.Do(lock) }
	defer unlock()
	pullCtx, cancelPull := context.WithCancel(ctx)
	if h.deployTimeout > 0 {
		pullCtx, cancelPull = context.WithTimeout(ctx, h.deployTimeout)
	}
	_, out.Commit, err = gitpkg.PullAndRecord(pullCtx, h.git, h.store, name, repo)
	cancelPull()
	if err != nil {
		return out, fmt.Errorf("%w: %v", ErrGitPull, err)
	}
	if out.Commit == "" {
		return out, ErrGitRevision
	}
	if out.Sent, err = h.gitCommitSent(name, host, out.Commit); err != nil || out.Sent != nil {
		out.AlreadySent = out.Sent != nil
		return out, err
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
		if h.deployTimeout > 0 {
			deployCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), h.deployTimeout)
		} else {
			deployCtx, cancel = context.WithCancel(context.WithoutCancel(ctx))
		}
		defer cancel()
	}
	// before runs once the plan is made and before anything is applied.
	out.Deploy, err = h.AutomateHostDeploy(deployCtx, name, GitAutoDeployActor+out.Commit, hostdeploy.ActionUp, "", true, func() error {
		unlock()
		// A go back may have paused auto-deploy while this was being planned.
		if now, err := h.store.Get(name); err != nil || !h.GitAutoDeploys(now) {
			return ErrGitAutoDeployOff
		}
		return nil
	})
	return out, err
}

// gitCommitSent is the newest deploy of commit sent to host for the stack, or
// nil. One that failed counts too, so a commit is sent once: the next deploy
// waits for a new commit or a person.
func (h *Handler) gitCommitSent(name, host, commit string) (*hostdeploy.Record, error) {
	records, err := h.ownRecords(name)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", hostdeploy.ErrUnreadable, err)
	}
	for _, r := range records { // newest first
		if r.Host == host && hostdeploy.IsDeploy(r.ActionName()) && r.Revision == commit && r.SentAt != nil {
			return r, nil
		}
	}
	return nil, nil
}

// lockStack takes the stack's local lock, as the pages' pull does, where this
// process has one.
func (h *Handler) lockStack(ctx context.Context, name string) (func(), error) {
	if h.agent == nil || h.agent.Dill() == nil {
		return func() {}, ctx.Err()
	}
	return h.agent.Dill().LockStackContext(ctx, name)
}
