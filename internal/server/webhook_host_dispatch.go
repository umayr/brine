package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
	"github.com/umayr/brine/internal/webhooks"
)

// hostTargetPrefix starts the target ID of a trigger that acts on a stack that
// deploys to a paired host. The rest is the host's ID.
const hostTargetPrefix = "host_"

func hostTargetID(host string) string { return hostTargetPrefix + host }

// hostActions are what automation can do on a host: start, stop and restart only
// where it is known to deploy now.
func hostActions(st *store.Stack, deploys bool) []string {
	out := []string{"plan"}
	if st.Git != nil {
		out = append(out, "git-sync")
	}
	out = append(out, "deploy", webhooks.ActionUpdate)
	if deploys {
		out = append(out, "start", "stop", "restart")
	}
	return out
}

// localViaAgent is whether stacks on this machine deploy through Brine's own
// agent, which is the host-stack path with hostdeploy.LocalHost as the host.
func (d *webhookDispatcher) localViaAgent() bool {
	return d.s.deploys.LocalRuns() && d.s.deploys.Ready()
}

// agentActions are what a trigger for this machine runs through its own agent
// when it deploys that way. Git sync stays where it was.
var agentActions = []string{"plan", "deploy", webhooks.ActionUpdate, "start", "stop", "restart", webhooks.ActionBackup, webhooks.ActionAutoUpdate}

// localAgentTrigger is whether a trigger targets this machine and runs through
// its own agent. The trigger's target ID is the same with the switch on or off,
// so that triggers made before it moved keep firing.
func (d *webhookDispatcher) localAgentTrigger(t webhooks.Trigger) bool {
	id := d.localTargetID()
	return id != "" && t.TargetID == id && d.localViaAgent() && slices.Contains(agentActions, t.Action)
}

// agentTrigger is whether a trigger runs through an agent: a paired host's, or
// Brine's own.
func (d *webhookDispatcher) agentTrigger(t webhooks.Trigger) bool {
	return strings.HasPrefix(t.TargetID, hostTargetPrefix) || d.localAgentTrigger(t)
}

// targets refuses a trigger whose stack deploys to another target than the
// trigger's. A sync for this machine is of the checkout, which lives here
// wherever the stack deploys.
func targets(t webhooks.Trigger, st *store.Stack) error {
	if host, ok := strings.CutPrefix(t.TargetID, hostTargetPrefix); ok {
		if st.Host != "" && st.Host == host {
			return nil
		}
	} else if st.Host == "" || t.Action == "git-sync" {
		return nil
	}
	return webhooks.ErrHostStack
}

// admitsTarget is targets for a request that is refused here, which it logs.
func admitsTarget(t webhooks.Trigger, st *store.Stack) error {
	err := targets(t, st)
	if err != nil {
		log.Printf("webhooks: %s on stack %q refused: %s", t.Action, st.Name, HostStackAutomationReason)
	}
	return err
}

// agentStack returns the stack of a trigger that runs through an agent. Whether
// it still deploys to the trigger's target is for targets to say.
func (d *webhookDispatcher) agentStack(ctx context.Context, t webhooks.Trigger) (*store.Stack, error) {
	if !d.s.deploys.Ready() || !d.agentTrigger(t) {
		return nil, webhooks.ErrUnsupported
	}
	return d.findStack(ctx, t.StackID)
}

// validateHost admits a trigger without calling the host: the stack, its target
// and the source rules. What the host can do right now is the run's to find out.
func (d *webhookDispatcher) validateHost(ctx context.Context, t webhooks.Trigger) error {
	st, err := d.agentStack(ctx, t)
	if err != nil {
		return err
	}
	if err := admitsTarget(t, st); err != nil {
		return err
	}
	if err := d.hostAdmits(st, t.Action); err != nil {
		return err
	}
	if d.localAgentTrigger(t) {
		return d.localAdmits(st, t.Action)
	}
	return nil
}

// localAdmits applies the engine check of a run to a trigger for a stack on this
// machine, so a trigger it refuses is not saved. A stop uses no project, so it
// does not apply to it, as on the stack page.
func (d *webhookDispatcher) localAdmits(st *store.Stack, action string) error {
	if action != "stop" && d.s.deploys.EngineBlocked(st) {
		return webhooks.ErrUnsupported
	}
	return nil
}

// hostAdmits is validateHost's check of one stack, without calling the host.
// Whether the host lists start, stop or restart is checked when it runs, not
// here.
func (d *webhookDispatcher) hostAdmits(st *store.Stack, action string) error {
	// A backup and an update rule are offered on the stack's page, not among a
	// trigger's actions.
	if action != webhooks.ActionBackup && action != webhooks.ActionAutoUpdate && !slices.Contains(hostActions(st, true), action) {
		return webhooks.ErrUnsupported
	}
	return nil
}

// hostAskTimeout bounds how long the options list waits for one host.
const hostAskTimeout = 2 * time.Second

// hostOptions lists what each host stack's target offers. Each host is asked
// once, all of them at the same time, and its answer serves all its stacks, so
// a slow or missing host costs one wait in total and touches only its own
// stacks: they are offered without start, stop and restart, and the list is
// marked partial.
func (d *webhookDispatcher) hostOptions(ctx context.Context, stacks []*store.Stack) (map[string]web.WebhookOption, bool) {
	out := map[string]web.WebhookOption{}
	if !d.s.deploys.Ready() {
		return out, false
	}
	eligible := []*store.Stack{}
	ask := map[string]bool{}
	for _, st := range stacks {
		if st.Host != "" && webhookStackID(st) != "" && d.hostAdmits(st, "plan") == nil {
			eligible = append(eligible, st)
			ask[st.Host] = true
		}
	}
	answers := make(map[string]error, len(ask))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for host := range ask {
		wg.Go(func() {
			askCtx, cancel := context.WithTimeout(ctx, hostAskTimeout)
			err := d.s.deploys.Deployable(askCtx, host)
			cancel()
			mu.Lock()
			answers[host] = err
			mu.Unlock()
		})
	}
	wg.Wait()
	partial := false
	for _, st := range eligible {
		err := answers[st.Host]
		// A host that answered that it cannot deploy has given its answer.
		if err != nil && !errors.Is(err, hostdeploy.ErrNotDeployable) {
			partial = true
		}
		id := webhookStackID(st)
		actions := hostActions(st, err == nil)
		if d.Validate(ctx, webhooks.Trigger{StackID: id, TargetID: hostTargetID(st.Host), Action: webhooks.ActionGitPush}) == nil {
			actions = append(actions, webhooks.ActionGitPush)
		}
		out[id] = web.WebhookOption{StackID: id, StackName: st.Name, TargetID: hostTargetID(st.Host), TargetName: d.s.web.HostName(st.Host), Actions: actions}
	}
	return out, partial
}

// executeHost runs an admitted trigger through the agent of the stack's target.
func (d *webhookDispatcher) executeHost(ctx context.Context, st *store.Stack, request webhooks.IncomingRequest, run *webhookRun) webhooks.TriggerResult {
	t := run.trigger
	action := hostdeploy.ActionUp
	switch t.Action {
	case "start", "stop", "restart":
		action = hostdeploy.Action(t.Action) // the same words as hostdeploy's
	}
	// A deploy on this machine is not cancelled when Brine stops: Brine waits
	// for it (see Deps.Drain), so the request waits for it too and
	// reports its outcome, within the request's own deadline.
	runCtx := ctx
	if d.localAgentTrigger(t) {
		var cancel context.CancelFunc
		if deadline, ok := ctx.Deadline(); ok {
			runCtx, cancel = context.WithDeadline(context.WithoutCancel(ctx), deadline)
		} else {
			runCtx, cancel = context.WithCancel(context.WithoutCancel(ctx))
		}
		defer cancel()
	}
	actor := triggerActor(t)
	before := func() error {
		if e := run.op.Started(runCtx); e != nil {
			return errHostHistory
		}
		return nil
	}
	out, err := retryHostBusy(runCtx, hostBusyPause, func() (hostdeploy.AutomateResult, error) {
		switch t.Action {
		case webhooks.ActionBackup:
			// A backup is a job run: it has no update to roll back.
			return d.s.deploys.Backup(runCtx, st.Name, t.Job, request.BackupID, before)
		case "deploy":
			return d.s.deploys.Unattended(runCtx, st.Name, actor, before)
		case webhooks.ActionUpdate:
			return d.s.deploys.UnattendedUpdate(runCtx, st.Name, actor, before)
		case webhooks.ActionAutoUpdate:
			if request.Change == nil {
				return hostdeploy.AutomateResult{}, hostdeploy.ErrNothingToUpdate
			}
			return d.s.deploys.RuleUpdate(runCtx, st.Name, actor, t, *request.Change, before)
		case "plan":
			return d.s.deploys.Plan(runCtx, st.Name, actor, action)
		}
		return d.s.deploys.Run(runCtx, st.Name, actor, action, "", before)
	})
	if errors.Is(err, hostdeploy.ErrNothingToUpdate) {
		return run.succeed()
	}
	if errors.Is(err, errHostHistory) {
		return run.unrecorded()
	}
	if t.Action == "plan" {
		if err != nil {
			return run.refuse(d.s.deploys.Reason(err))
		}
		return run.succeed()
	}
	if !out.Sent && err != nil {
		if t.Action == webhooks.ActionBackup {
			return run.refuse(d.backupRefusal(err, t.Job))
		}
		return run.refuse(d.s.deploys.Reason(err))
	}
	// The operation stays open until the record says how the deploy ended.
	if sent, ok := sentResult(st.Name, out); ok {
		return sent
	}
	d.settleRule(runCtx, t, request, out.Record)
	ended, kind, outcome, effects, reason := recordResult(out.Record)
	run.result.Status, run.result.Outcome, run.result.Reason = ended.Status, ended.Outcome, ended.Reason
	if out.Sent && out.Record != nil {
		run.result.Deploy = &webhooks.DeployRef{Stack: st.Name, ID: out.Record.RequestID}
	}
	run.op.Report(eventVersion(out.Record), eventSnapshots(out.Record))
	run.finish(kind, outcome, effects, reason)
	return run.result
}

func triggerActor(t webhooks.Trigger) string {
	if t.Schedule != nil {
		return web.ScheduleActor + t.Name
	}
	return "webhook: " + t.Name
}

// hostBusyPause is between tries at a host that is taking two other uploads.
const hostBusyPause = 10 * time.Second

// retryHostBusy tries send again while the host refuses the upload for being
// busy, until ctx ends. Such a refusal sends nothing.
func retryHostBusy(ctx context.Context, pause time.Duration, send func() (hostdeploy.AutomateResult, error)) (hostdeploy.AutomateResult, error) {
	for {
		out, err := send()
		if out.Sent || !errors.Is(err, hostdeploy.ErrHostBusy) {
			return out, err
		}
		select {
		case <-ctx.Done():
			return out, err
		case <-time.After(pause):
		}
	}
}

// backupRefusal is hostRefusal with the two refusals of a job that say what to
// do next, as the job route words them.
func (d *webhookDispatcher) backupRefusal(err error, job string) string {
	switch {
	case hostdeploy.NeedsRetry(err, job):
		return "job_retry_required"
	case hostdeploy.UnknownJob(err):
		return "unknown_job"
	}
	return d.s.deploys.Reason(err)
}

// BackupTargetID is the target a stack's backup schedule is bound to: where the
// stack deploys now.
func (d *webhookDispatcher) BackupTargetID(st *store.Stack) string {
	if st.Host != "" {
		return hostTargetID(st.Host)
	}
	return d.localTargetID()
}

// eventVersion tells the files and images of one deploy from those of another,
// or is empty when the record does not say.
func eventVersion(rec *hostdeploy.Record) string {
	if rec == nil || rec.FilesDigest == "" {
		return ""
	}
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil {
		return ""
	}
	sum := sha256.New()
	fmt.Fprintln(sum, rec.FilesDigest)
	for _, image := range plan.GetImages().GetItems() {
		fmt.Fprintln(sum, image.GetReference(), image.GetId())
	}
	return hex.EncodeToString(sum.Sum(nil)[:8])
}

// eventSnapshots is what an operation's event says of its saves and restores.
// An unanswered request says nothing of them.
func eventSnapshots(rec *hostdeploy.Record) []webhooks.EventSnapshot {
	if rec == nil {
		return nil
	}
	var out, expired []webhooks.EventSnapshot
	for _, x := range hostdeploy.SnapshotResults(rec) {
		e := webhooks.EventSnapshot{Service: x.Service, Operation: x.Operation, State: x.State, ID: x.ID}
		if x.Operation == "expire" {
			expired = append(expired, e)
		} else {
			out = append(out, e)
		}
	}
	// An event holds only so many: those only marked expired go last.
	return append(out, expired...)
}

var errHostHistory = errors.New("operation history unavailable")

// hostOutcome turns what Dill answered into the operation's words. It never
// reports more than Dill said: anything but a final outcome is unknown.
func hostOutcome(out hostdeploy.AutomateResult) (kind string, outcome webhooks.Outcome, effects, reason string) {
	unknown := func() (string, webhooks.Outcome, string, string) {
		return "operation.outcome_unknown", "unknown", "unknown", "execution_unconfirmed"
	}
	rec := out.Record
	if rec == nil || !rec.Final() {
		return unknown()
	}
	// A rolled-back update is a failure that says the previous containers are
	// back.
	if rec.RollbackState() == hostdeploy.RolledBack {
		return "operation.completed", "failure", "unknown", "rolled_back"
	}
	switch rec.Outcome {
	case hostdeploy.OutcomeSucceeded:
		return "operation.completed", "success", "unknown", ""
	case hostdeploy.OutcomeFailed:
		return "operation.completed", "failure", "unknown", "execution_failed"
	case hostdeploy.OutcomeCancelled:
		return "operation.completed", "failure", "unknown", "cancelled"
	case hostdeploy.OutcomeDeclined:
		// A failed preflight check is one Dill word worth keeping: it says what
		// to fix. It is not retried.
		if rec.Reason == "check_failed" {
			return "operation.rejected", "unavailable", "none", string(rec.Reason)
		}
		return "operation.rejected", "unavailable", "none", "target_declined"
	}
	return unknown()
}
