package server

import (
	"context"
	"net/url"
	"strings"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// A Git push trigger is a second way to start a stack's Git auto-deploy, so
// that it need not wait for the next pull. It adds no rule and lifts none.

var (
	_ webhooks.PushMatcher  = (*webhookDispatcher)(nil)
	_ webhooks.PushDeferrer = (*webhookDispatcher)(nil)
)

// pushStack is the stack of a push trigger while it still deploys to the
// trigger's target and has Git auto-deploy on.
func (d *webhookDispatcher) pushStack(ctx context.Context, t webhooks.Trigger) (*store.Stack, error) {
	st, err := d.findStack(ctx, t.StackID)
	if err != nil {
		return nil, err
	}
	if t.TargetID == "" || t.TargetID != d.BackupTargetID(st) {
		return nil, webhooks.ErrHostStack
	}
	if !d.s.deploys.AutoDeploys(st) {
		return nil, webhooks.ErrUnsupported
	}
	return st, nil
}

func (d *webhookDispatcher) Matches(ctx context.Context, t webhooks.Trigger, push webhooks.Push) (bool, error) {
	st, err := d.pushStack(ctx, t)
	if err != nil {
		return false, err
	}
	if push.Branch != st.Git.Branch {
		return false, nil
	}
	want := repository(st.Git.URL)
	for _, address := range push.URLs {
		if want != "" && repository(address) == want {
			return true, nil
		}
	}
	return false, nil
}

// repository reduces a repository's address to its host name and path, so that
// the HTTPS and SSH addresses of one repository are the same. Forges ignore the
// case of both.
func repository(address string) string {
	var host, path string
	if strings.Contains(address, "://") {
		u, err := url.Parse(address)
		if err != nil {
			return ""
		}
		host, path = u.Hostname(), u.Path
	} else {
		at, rest, ok := strings.Cut(address, ":")
		if !ok || strings.Contains(at, "/") {
			return ""
		}
		host, path = at[strings.LastIndex(at, "@")+1:], rest
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if host == "" || path == "" {
		return ""
	}
	return strings.ToLower(host + "/" + path)
}

// Deferred owes the stack a pass for a push that was not queued.
func (d *webhookDispatcher) Deferred(ctx context.Context, t webhooks.Trigger) {
	if st, err := d.pushStack(ctx, t); err == nil {
		d.s.gitDeployer.Owe(st.ID)
	}
}

// executePush runs one auto-deploy pass of the stack and reports what it did,
// never more than the deploy's record says.
func (d *webhookDispatcher) executePush(ctx context.Context, t webhooks.Trigger, request webhooks.IncomingRequest) webhooks.TriggerResult {
	result := webhooks.TriggerResult{Status: "rejected", Outcome: "unavailable", Reason: "admission_denied", OperationID: request.ID}
	st, err := d.pushStack(ctx, t)
	if err != nil {
		return result
	}
	if err := d.fetchRepository(ctx, st); err != nil {
		result.Reason = "git_pull_failed"
		return result
	}
	out, err := d.s.gitDeployer.Now(ctx, st.ID)
	if out.Held != nil && err == nil {
		waits, err := d.hold(ctx, st, t, request, &hostdeploy.HeldError{Runs: out.Held.Runs, NotNow: out.Held.NotNow, Asked: out.Held.Said}, out.Commit)
		if err == nil {
			return waits
		}
		result.Reason = d.s.deploys.Reason(err)
		return result
	}
	if out.Cancelled {
		result.Reason = hostdeploy.WaitCancelled
		return result
	}
	if sent, ok := sentResult(out.Deploy); ok {
		return sent
	}
	// An earlier pass sent this commit and its deploy is still unanswered.
	if err == nil && out.AlreadySent {
		if sent, ok := sentResult(hostdeploy.AutomateResult{Record: out.Sent, Sent: true}); ok {
			return sent
		}
	}
	switch {
	case out.Deploy.Sent:
		kind, outcome, _, reason := deploys.OperationOutcome(out.Deploy)
		result.Outcome, result.Reason = outcome, reason
		switch kind {
		case "operation.completed":
			result.Status = "completed"
		case "operation.outcome_unknown":
			result.Status = "unknown"
		}
	case err != nil:
		result.Reason = d.s.deploys.Reason(err)
	case out.AlreadySent:
		result.Reason = "commit_already_sent"
		// An earlier request with no final answer stays unknown here too.
		if !out.Sent.Final() {
			result.Status, result.Outcome, result.Reason = "unknown", "unknown", "execution_unconfirmed"
		}
	default:
		result.Status, result.Outcome, result.Reason = "completed", "success", "nothing_to_deploy"
	}
	return result
}
