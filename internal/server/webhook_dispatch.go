package server

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"path/filepath"
	"strings"
	"time"

	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
	"github.com/umayr/brine/internal/webhooks"
)

type webhookDispatcher struct{ s *Server }

func hookDigest(prefix, identity string) string {
	sum := sha256.Sum256([]byte(identity))
	return prefix + hex.EncodeToString(sum[:])
}
func webhookStackID(st *store.Stack) string {
	if st == nil {
		return ""
	}
	return webhooks.StackID(st.ID, st.CreatedAt)
}
func (d *webhookDispatcher) localTargetID() string {
	r := d.s.Agent.Dill()
	if (r.Engine != "docker" && r.Engine != "podman") || !filepath.IsAbs(r.Socket) || filepath.Clean(r.Socket) != r.Socket {
		return ""
	}
	return hookDigest("local_", r.Engine+"\x00"+r.Socket)
}
func (d *webhookDispatcher) findStack(ctx context.Context, id string) (*store.Stack, error) {
	if ctx.Err() != nil {
		return nil, webhooks.ErrUnsupported
	}
	stacks, e := d.s.Stacks.List()
	if e != nil {
		return nil, webhooks.ErrUnsupported
	}
	for _, candidate := range stacks {
		if webhookStackID(candidate) == id {
			st, e := d.s.Stacks.Get(candidate.ID)
			if e != nil || webhookStackID(st) != id {
				return nil, webhooks.ErrUnsupported
			}
			return st, nil
		}
	}
	return nil, webhooks.ErrUnsupported
}

// HostStackAutomationReason is why a trigger does not act on a stack whose
// target is no longer the trigger's. A trigger for this machine never deploys,
// starts, stops or restarts a stack that deploys to a host (it may still sync the
// Git checkout, which lives here), and one for a host never acts on a stack that
// moved.
const HostStackAutomationReason = "trigger_target_changed"

// Validate grants no browser identity. Source and engine checks remain the
// runner's real gates, never a duplicate Dill planner.
func (d *webhookDispatcher) Validate(ctx context.Context, t webhooks.Trigger) error {
	if t.Action == webhooks.ActionGitPush {
		_, err := d.pushStack(ctx, t)
		return err
	}
	if d.agentTrigger(t) {
		return d.validateHost(ctx, t)
	}
	if t.TargetID == "" || t.TargetID != d.localTargetID() {
		return webhooks.ErrUnsupported
	}
	allowed := false
	for _, a := range webhooks.Actions {
		// Update pulls through an agent; the direct runner cannot.
		if a == t.Action && a != webhooks.ActionUpdate {
			allowed = true
		}
	}
	if !allowed {
		return webhooks.ErrUnsupported
	}
	runner := d.s.Agent.Dill()
	if runner.CheckSource == nil || runner.ResolveStack == nil {
		return webhooks.ErrUnsupported
	}
	st, e := d.findStack(ctx, t.StackID)
	if e != nil {
		return e
	}
	if e = admitsTarget(t, st); e != nil {
		return e
	}
	id, _, e := runner.ResolveStack(st.PklPath)
	if e != nil || id != st.ID || runner.CheckSource(st.PklPath) != nil {
		return webhooks.ErrUnsupported
	}
	content, e := d.s.Stacks.ReadPkl(st.ID)
	if e != nil {
		return webhooks.ErrUnsupported
	}
	declared := pkl.DeclaredEngine(content)
	if declared != "" && declared != runner.Engine {
		return webhooks.ErrUnsupported
	}
	if t.Action == "git-sync" && st.Git == nil {
		return webhooks.ErrUnsupported
	}
	return nil
}

func (d *webhookDispatcher) WebhookOptions(ctx context.Context) ([]web.WebhookOption, error) {
	out := []web.WebhookOption{}
	stacks, e := d.s.Stacks.List()
	if e != nil {
		return nil, webhooks.ErrUnsupported
	}
	partial := false
	for _, st := range stacks {
		if ctx.Err() != nil {
			return out, webhooks.ErrPartialInventory
		}
		sid, tid := webhookStackID(st), d.localTargetID()
		// A host stack has no local choice; its host's choices follow.
		if sid == "" || tid == "" || st.Host != "" {
			continue
		}
		actions := []string{}
		if d.Validate(ctx, webhooks.Trigger{StackID: sid, TargetID: tid, Action: "plan"}) == nil {
			for _, a := range webhooks.Actions {
				if a == webhooks.ActionGitPush {
					if d.Validate(ctx, webhooks.Trigger{StackID: sid, TargetID: tid, Action: a}) != nil {
						continue
					}
				}
				if (a != "git-sync" || st.Git != nil) && (a != webhooks.ActionUpdate || d.localViaAgent()) {
					actions = append(actions, a)
				}
			}
		}
		if len(actions) > 0 {
			out = append(out, web.WebhookOption{StackID: sid, StackName: st.Name, TargetID: tid, TargetName: "Local / " + d.s.Config.Engine, Actions: actions})
		}
	}
	// Local inventory is evaluated before network probes so an unavailable remote
	// cannot discard verified local choices in this bounded discovery window.
	hostOpts, hostPartial := d.hostOptions(ctx, stacks)
	partial = partial || hostPartial
	for _, st := range stacks {
		if ctx.Err() != nil {
			return out, webhooks.ErrPartialInventory
		}
		if opt, ok := hostOpts[webhookStackID(st)]; ok && st.Host != "" {
			out = append(out, opt)
		}
	}
	if partial {
		return out, webhooks.ErrPartialInventory
	}
	return out, nil
}

// Execute acts on one request and journals it as an operation, whatever its
// target. A push has no operation of its own.
func (d *webhookDispatcher) Execute(ctx context.Context, t webhooks.Trigger, request webhooks.IncomingRequest) webhooks.TriggerResult {
	ctx = context.WithValue(ctx, webhookRequestKey{}, request.ID)
	if t.Action == webhooks.ActionGitPush {
		return d.executePush(ctx, t, request)
	}
	run := &webhookRun{trigger: t, result: webhooks.TriggerResult{Status: "rejected", Reason: "admission_denied", OperationID: request.ID}}
	source, target := "unknown", webhooks.Resource{ID: t.TargetID, Kind: "local"}
	st, lookupErr := d.findStack(ctx, t.StackID)
	if lookupErr == nil {
		run.id, run.name, source = st.ID, st.Name, "workspace"
		if st.Git != nil {
			source = "git"
		}
		lookupErr = targets(t, st)
	}
	if strings.HasPrefix(t.TargetID, hostTargetPrefix) {
		target.Kind = "host"
		if lookupErr == nil {
			target.Name = d.s.web.HostName(st.Host)
		}
	}
	var err error
	run.op, err = d.s.webhooks.BeginOperation(ctx, webhooks.Event{ID: request.ID, Stack: webhooks.Resource{ID: t.StackID, Name: run.name, Kind: "stack"}, Source: webhooks.Resource{Kind: source}, Target: target, Action: t.EventAction()})
	// A request that was held kept its operation open.
	if errors.Is(err, webhooks.ErrConflict) && request.Waited() {
		run.op, err = d.s.webhooks.ResumeOperation(request.ID), nil
	}
	switch {
	case errors.Is(err, webhooks.ErrCapacity), errors.Is(err, webhooks.ErrInvalid):
		return webhooks.TriggerResult{Status: "rejected", Reason: "operation_journal_capacity", OperationID: request.ID}
	case err != nil:
		return run.unrecorded()
	case errors.Is(lookupErr, webhooks.ErrHostStack):
		return run.refuse(HostStackAutomationReason)
	case lookupErr != nil, d.Validate(ctx, t) != nil:
		return run.refuse("admission_denied")
	}
	// The operation is open, so neither a pull nor a deploy opens another.
	ctx = context.WithValue(ctx, webhookObservedOperationKey{}, true)
	switch {
	case t.Action == "git-sync":
		return d.gitSync(ctx, run)
	case !d.agentTrigger(t):
		// Whatever else is admitted for this machine needs Brine's own agent.
		return run.refuse("local_deploys_off")
	}
	return d.executeHost(ctx, st, request, run)
}

// webhookRun is one request being acted on, with the operation it is journaled
// as.
type webhookRun struct {
	trigger webhooks.Trigger
	name    string // of the stack
	id      store.StackID
	op      *webhooks.Operation
	result  webhooks.TriggerResult
}

// finish journals how the operation ended.
func (r *webhookRun) finish(kind string, outcome webhooks.Outcome, effects, reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if r.op.Finish(ctx, kind, outcome, effects, reason) != nil {
		r.result.Status, r.result.Reason = "unknown", "operation_history_unavailable"
		r.result.Outcome = cmp.Or(r.result.Outcome, "unknown")
	}
}

// refuse ends a request that did nothing. The reason is journaled, so that it
// shows in Activity, and logged.
func (r *webhookRun) refuse(reason string) webhooks.TriggerResult {
	left := ""
	if r.trigger.Action == "stop" {
		left = "; it was not stopped"
	}
	log.Printf("webhooks: %s on stack %q refused: %s%s", r.trigger.Action, r.name, reason, left)
	r.result.Reason = reason
	r.finish("operation.rejected", "unavailable", "none", reason)
	return r.result
}

// succeed ends a request that had nothing to send.
func (r *webhookRun) succeed() webhooks.TriggerResult {
	r.result.Status, r.result.Outcome, r.result.Reason = "completed", "success", ""
	r.finish("operation.completed", "success", "none", "")
	return r.result
}

// unrecorded is a request whose operation could not be journaled.
func (r *webhookRun) unrecorded() webhooks.TriggerResult {
	return webhooks.TriggerResult{Status: "unknown", Outcome: "unknown", Reason: "operation_history_unavailable", OperationID: r.result.OperationID}
}

// Keep compilation tied to the existing Dill boundary; no alternative executor
// or shell-command API is introduced by this adapter.
var _ webhooks.TriggerDispatcher = (*webhookDispatcher)(nil)

// ActivityNames resolves opaque webhook stack IDs and the local target ID for the
// Activity list. It reads only the local stack inventory and never contacts a host.
func (d *webhookDispatcher) ActivityNames() (map[string]string, string, error) {
	stacks, e := d.s.Stacks.List()
	if e != nil {
		return nil, "", webhooks.ErrUnsupported
	}
	names := make(map[string]string, len(stacks))
	for _, st := range stacks {
		if id := webhookStackID(st); id != "" {
			names[id] = hosts.StackAt(d.s.web, st.Host, st.Name)
		}
	}
	return names, d.localTargetID(), nil
}

// gitSync pulls a stack's checkout under the stack's lock, as a plan reads it. It
// is the same for a stack on this machine and one that deploys to a host: the
// source lives in Brine either way.
func (d *webhookDispatcher) gitSync(ctx context.Context, run *webhookRun) webhooks.TriggerResult {
	admission, cancel := context.WithTimeout(ctx, 30*time.Second)
	unlock, err := d.s.deploys.Lock(admission, run.id)
	cancel()
	if err != nil {
		return run.refuse("stack_busy")
	}
	defer unlock()
	// The stack and its source can change while the sync waits.
	if d.Validate(ctx, run.trigger) != nil {
		return run.refuse("admission_denied")
	}
	st, err := d.findStack(ctx, run.trigger.StackID)
	if err != nil {
		return run.refuse("source_unavailable")
	}
	repo, err := d.s.Stacks.RepoDir(st.ID)
	if err != nil {
		return run.refuse("source_unavailable")
	}
	observed := &webhookLifecycleObserver{op: run.op, ctx: ctx}
	pullCtx := gitpkg.WithPullObserver(ctx, &webhookPullObserver{observed})
	// The pull observer receives the same error through Finished and is the
	// sole source of the journaled outcome; an unobserved return stays unknown.
	if err := d.fetchRepository(ctx, st); err != nil {
		run.result.Outcome = "unavailable"
		return run.refuse("git_pull_failed")
	}
	_, _, _ = gitpkg.PullAndRecord(pullCtx, d.s.Git, d.s.Stacks, st.ID, repo, st.Git)
	if observed.finished {
		return observed.result
	}
	return run.unrecorded()
}

// fetchRepository fetches the repository a stack was added from: the stack's
// checkout is a copy, which a pull only brings up to what that holds.
func (d *webhookDispatcher) fetchRepository(ctx context.Context, st *store.Stack) error {
	if st.Git == nil || st.Git.Repository == "" {
		return nil
	}
	_, err := d.s.repos.Fetch(ctx, st.Git.Repository)
	return err
}
