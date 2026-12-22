package server

import (
	"context"
	"errors"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
	"github.com/umayr/brine/internal/webhooks"
)

// hostTargetPrefix starts the target ID of a trigger that acts on a stack that
// deploys to a paired host. The rest is the host's ID.
const hostTargetPrefix = "host_"

func hostTargetID(host string) string { return hostTargetPrefix + host }

// hostActions are what automation can do on a host. Start, stop and restart
// are offered when listed says the host lists them.
func hostActions(st *store.Stack, git bool, listed func(action string) bool) []string {
	out := []string{"plan"}
	if st.Git != nil && git {
		out = append(out, "git-sync")
	}
	out = append(out, "deploy")
	for _, a := range []string{hostdeploy.ActionStart, hostdeploy.ActionStop, hostdeploy.ActionRestart} {
		if listed(a) {
			out = append(out, a)
		}
	}
	return out
}

// anyAction admits every action a host may list; the run finds out what it does.
func anyAction(string) bool { return true }

// localViaAgent is whether stacks on this machine deploy through Brine's own
// agent, which is the host-stack path with hostdeploy.LocalHost as the host.
func (d *webhookDispatcher) localViaAgent() bool {
	return d.s.deployDir != nil && d.s.deployDir.local != nil && d.s.web != nil && d.s.web.HostDeployReady()
}

// agentActions are what a trigger for this machine runs through its own agent
// when it deploys that way. Git sync stays where it was.
var agentActions = []string{"plan", "deploy", "start", "stop", "restart", webhooks.ActionBackup}

// localAgentTrigger is whether a trigger targets this machine and runs through
// its own agent. The trigger's target ID is the same with the switch on or off,
// so that triggers made before it moved keep firing.
func (d *webhookDispatcher) localAgentTrigger(t webhooks.Trigger) bool {
	id := d.localTargetID()
	return id != "" && t.TargetID == id && d.localViaAgent() && slices.Contains(agentActions, t.Action)
}

// hostStack returns the stack of a trigger when the trigger still matches the
// host the stack deploys to. For a trigger of this machine's own target, that
// is a stack that has no host.
func (d *webhookDispatcher) hostStack(ctx context.Context, t webhooks.Trigger) (*store.Stack, error) {
	if d.s.web == nil || !d.s.web.HostDeployReady() {
		return nil, webhooks.ErrUnsupported
	}
	st, err := d.findStack(ctx, t.StackID)
	if err != nil {
		return nil, err
	}
	if d.localAgentTrigger(t) {
		if st.Host != "" {
			return nil, webhooks.ErrHostStack
		}
		return st, nil
	}
	if st.Host == "" || hostTargetID(st.Host) != t.TargetID {
		return nil, webhooks.ErrHostStack
	}
	return st, nil
}

// validateHost admits a trigger without calling the host: the stack, its target
// and the source rules. What the host can do right now is the run's to find out.
func (d *webhookDispatcher) validateHost(ctx context.Context, t webhooks.Trigger) error {
	st, err := d.hostStack(ctx, t)
	if err != nil {
		return err
	}
	manual, err := d.manualIntentStacks()
	if err != nil {
		return err
	}
	if err := d.hostAdmits(st, t.Action, manual); err != nil {
		return err
	}
	if d.localAgentTrigger(t) {
		return d.localAdmits(ctx, st, t.Action)
	}
	return nil
}

// localAdmits applies to a trigger for a stack on this machine the gates the
// dill program applied: the retired strict-secret record and unknown or
// secret-enabled container history, and the record's source protection. A stop
// uses no project, so neither applies to it, as on the stack page.
func (d *webhookDispatcher) localAdmits(ctx context.Context, st *store.Stack, action string) error {
	if action == "stop" {
		return nil
	}
	// The engine check of a run, so a trigger it refuses is not saved.
	if d.s.web.HostEngineBlocked(st) {
		return webhooks.ErrUnsupported
	}
	if err := d.s.localGate(ctx, st.Name); err != nil {
		// Offering the choices of the trigger form is not a request.
		if ctx.Value(webhookDiscoveryKey{}) == nil {
			log.Printf("webhooks: %s on stack %q refused by the legacy secret gate: %v", action, st.Name, err)
		}
		return webhooks.ErrUnsupported
	}
	runner := d.s.agent.Dill()
	if runner.CheckSourceProtection != nil {
		if runner.CheckSourceProtection(st.Name) != nil {
			return webhooks.ErrUnsupported
		}
	} else if st.SourceHistory != nil {
		return webhooks.ErrUnsupported
	}
	return nil
}

// hostAdmits is validateHost's check of one stack, without calling the host.
// Whether the host lists start, stop or restart is checked when it runs, not
// here.
func (d *webhookDispatcher) hostAdmits(st *store.Stack, action string, manual map[string]bool) error {
	// A backup is offered on the stack's page, not among a trigger's actions.
	if action != webhooks.ActionBackup && !slices.Contains(hostActions(st, d.s.git != nil, anyAction), action) {
		return webhooks.ErrUnsupported
	}
	if st.RemoteGit != nil || manual[st.Name] {
		return webhooks.ErrUnsupported
	}
	return nil
}

// manualIntentStacks names the stacks with a retained manual deploy request,
// which no trigger acts on.
func (d *webhookDispatcher) manualIntentStacks() (map[string]bool, error) {
	intents, ok := d.s.store.(store.ManualDeploymentStore)
	if !ok {
		return nil, webhooks.ErrUnsupported
	}
	rows, err := intents.ListManualIntents()
	if err != nil {
		return nil, webhooks.ErrUnsupported
	}
	out := make(map[string]bool, len(rows))
	for _, row := range rows {
		out[row.Stack] = true
	}
	return out, nil
}

// hostAskTimeout bounds how long the options list waits for one host.
const hostAskTimeout = 2 * time.Second

type hostAnswer struct {
	listed []string
	err    error
}

// hostOptions lists what each host stack's target offers. Each host is asked
// once, all of them at the same time, and its answer serves all its stacks, so
// a slow or missing host costs one wait in total and touches only its own
// stacks: they are offered without start, stop and restart, and the list is
// marked partial.
func (d *webhookDispatcher) hostOptions(ctx context.Context, stacks []*store.Stack) (map[string]web.WebhookOption, bool) {
	out := map[string]web.WebhookOption{}
	if d.s.web == nil || !d.s.web.HostDeployReady() {
		return out, false
	}
	// Unreadable manual-request state hides every host stack, so the list says
	// it is partial rather than looking complete.
	manual, err := d.manualIntentStacks()
	if err != nil {
		return out, true
	}
	eligible := []*store.Stack{}
	ask := map[string]bool{}
	for _, st := range stacks {
		if st.Host != "" && webhookStackID(st) != "" && d.hostAdmits(st, "plan", manual) == nil {
			eligible = append(eligible, st)
			ask[st.Host] = true
		}
	}
	answers := make(map[string]hostAnswer, len(ask))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for host := range ask {
		wg.Go(func() {
			askCtx, cancel := context.WithTimeout(ctx, hostAskTimeout)
			listed, err := d.s.web.HostActions(askCtx, host)
			cancel()
			mu.Lock()
			answers[host] = hostAnswer{listed, err}
			mu.Unlock()
		})
	}
	wg.Wait()
	partial := false
	for _, st := range eligible {
		a := answers[st.Host]
		// A host that answered that it cannot deploy has given its answer.
		if a.err != nil && !errors.Is(a.err, hostdeploy.ErrNotDeployable) {
			partial = true
		}
		listed := func(action string) bool { return a.err == nil && slices.Contains(a.listed, action) }
		id := webhookStackID(st)
		out[id] = web.WebhookOption{StackID: id, StackName: st.Name, TargetID: hostTargetID(st.Host), TargetName: d.s.web.HostName(st.Host), Actions: hostActions(st, d.s.git != nil, listed)}
	}
	return out, partial
}

func (d *webhookDispatcher) executeHost(ctx context.Context, t webhooks.Trigger, request webhooks.IncomingRequest) webhooks.TriggerResult {
	result := webhooks.TriggerResult{Status: "rejected", Reason: "admission_denied", OperationID: request.ID}
	local := d.localAgentTrigger(t)
	targetKind := "host"
	if local {
		targetKind = "local"
	}
	st, lookupErr := d.hostStack(ctx, t)
	source, name, hostName := "unknown", "", ""
	if lookupErr == nil {
		name, source = st.Name, "workspace"
		if st.Git != nil {
			source = "git"
		}
		hostName = d.s.web.HostName(st.Host)
		if local {
			hostName = ""
		}
	} else if cur, err := d.findStack(ctx, t.StackID); err == nil {
		name = cur.Name
	}
	op, err := d.s.webhooks.BeginOperation(ctx, webhooks.Event{ID: request.ID, Stack: webhooks.Resource{ID: t.StackID, Name: name, Kind: "stack"}, Source: webhooks.Resource{Kind: source}, Target: webhooks.Resource{ID: t.TargetID, Name: hostName, Kind: targetKind}, Action: t.Action})
	if err != nil {
		if errors.Is(err, webhooks.ErrCapacity) || errors.Is(err, webhooks.ErrInvalid) {
			return webhooks.TriggerResult{Status: "rejected", Reason: "operation_journal_capacity", OperationID: request.ID}
		}
		return webhooks.TriggerResult{Status: "unknown", Outcome: "unknown", Reason: "operation_history_unavailable", OperationID: request.ID}
	}
	finish := func(kind, outcome, effects, reason string) {
		saveCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if op.Finish(saveCtx, kind, outcome, effects, reason) != nil {
			result.Status, result.Reason = "unknown", "operation_history_unavailable"
			if result.Outcome == "" {
				result.Outcome = "unknown"
			}
		}
	}
	refuse := func(reason string) webhooks.TriggerResult {
		log.Printf("webhooks: %s on host stack %q refused: %s", t.Action, name, reason)
		result.Reason = reason
		finish("operation.rejected", "unavailable", "none", reason)
		return result
	}
	if lookupErr != nil {
		if errors.Is(lookupErr, webhooks.ErrHostStack) {
			return refuse(HostStackAutomationReason)
		}
		return refuse("admission_denied")
	}
	if d.validateHost(ctx, t) != nil {
		return refuse("admission_denied")
	}
	// A deploy waits for a person's review where this machine is set up for one.
	if local && t.Action == "deploy" && d.s.cfg.StagingSocket != "" {
		result.Status, result.Reason = "awaiting_review", "interactive_review_required"
		finish("operation.rejected", "unavailable", "none", "interactive_review_required")
		return result
	}
	if t.Action == "git-sync" {
		// The operation is already open, so the pull does not open another.
		ctx = context.WithValue(ctx, webhookObservedOperationKey{}, true)
		return d.gitSync(ctx, st, op, request, finish, &result)
	}
	action := hostdeploy.ActionUp
	switch t.Action {
	case "start", "stop", "restart":
		action = t.Action // the same words as hostdeploy's
	}
	// A deploy on this machine is not cancelled when Brine stops: Brine waits
	// for it (see Server.SetShutdownDrain), so the request waits for it too and
	// reports its outcome, within the request's own deadline.
	runCtx := ctx
	if local {
		var cancel context.CancelFunc
		if deadline, ok := ctx.Deadline(); ok {
			runCtx, cancel = context.WithDeadline(context.WithoutCancel(ctx), deadline)
		} else {
			runCtx, cancel = context.WithCancel(context.WithoutCancel(ctx))
		}
		defer cancel()
	}
	// The operation is already open, so the deploy it sends does not open another.
	runCtx = context.WithValue(runCtx, webhookObservedOperationKey{}, true)
	actor := "webhook: " + t.Name
	before := func() error {
		if e := op.Started(runCtx); e != nil {
			return errHostHistory
		}
		return nil
	}
	var out hostdeploy.AutomateResult
	switch t.Action {
	case webhooks.ActionBackup:
		// A backup is a job run: it has no update to roll back.
		out, err = d.s.web.AutomateHostBackup(runCtx, st.Name, t.Job, request.BackupID, before)
	case "deploy":
		out, err = d.s.web.AutomateUnattendedDeploy(runCtx, st.Name, actor, before)
	default:
		out, err = d.s.web.AutomateHostDeploy(runCtx, st.Name, actor, action, "", t.Action != "plan", before)
	}
	if errors.Is(err, errHostHistory) {
		return webhooks.TriggerResult{Status: "unknown", Outcome: "unknown", Reason: "operation_history_unavailable", OperationID: request.ID}
	}
	if t.Action == "plan" {
		if err != nil {
			return refuse(d.hostRefusal(err))
		}
		result.Status, result.Outcome, result.Reason = "completed", "success", ""
		finish("operation.completed", "success", "none", "")
		return result
	}
	if !out.Sent && err != nil {
		if t.Action == webhooks.ActionBackup {
			return refuse(d.backupRefusal(err, t.Job))
		}
		return refuse(d.hostRefusal(err))
	}
	kind, outcome, effects, reason := hostOutcome(out)
	switch kind {
	case "operation.rejected":
		result.Status, result.Outcome = "rejected", outcome
	case "operation.outcome_unknown":
		result.Status, result.Outcome = "unknown", "unknown"
	default:
		result.Status, result.Outcome = "completed", outcome
	}
	result.Reason = reason
	op.Report(eventSnapshots(out.Record))
	finish(kind, outcome, effects, reason)
	return result
}

// backupRefusal is hostRefusal with the two refusals of a job that say what to
// do next, as the job route words them.
func (d *webhookDispatcher) backupRefusal(err error, job string) string {
	var refused *hostdeploy.Refused
	switch {
	case hostdeploy.NeedsRetry(err, job):
		return "job_retry_required"
	case errors.As(err, &refused) && refused.Refusal.GetDetail() == "unknown job":
		return "unknown_job"
	}
	return d.hostRefusal(err)
}

// BackupTargetID is the target a stack's backup schedule is bound to: where the
// stack deploys now.
func (d *webhookDispatcher) BackupTargetID(st *store.Stack) string {
	if st.Host != "" {
		return hostTargetID(st.Host)
	}
	return d.localTargetID()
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

// hostRefusal names why nothing was sent. Every reason is a fixed word: Dill's
// own text and the host's details never go into the journal.
func (d *webhookDispatcher) hostRefusal(err error) string { return hostRefusalReason(d.s.web, err) }

func hostRefusalReason(w *web.Handler, err error) string {
	var blocked *hostdeploy.BlockedError
	var refused *hostdeploy.Refused
	var secret *secretfiles.Error
	var fallback *hostdeploy.FallbackError
	switch {
	case errors.As(err, &blocked):
		// A request this process is still driving is busy, as a local stack is when
		// its lock is held. One left by an earlier process, like an unknown
		// outcome, needs someone to read its status.
		if w != nil && w.HostRunActive(blocked.Record.Stack, blocked.Record.RequestID) {
			return "stack_busy"
		}
		return "unresolved_request"
	case errors.Is(err, hostdeploy.ErrReviewReplaced):
		return "review_replaced"
	case errors.Is(err, hostdeploy.ErrHostBusy):
		return "host_busy"
	case errors.Is(err, web.ErrHostSource), errors.As(err, new(*hostdeploy.SourceError)):
		return "source_unavailable"
	case errors.As(err, &fallback):
		if fallback.Fallback == hostdeploy.FallbackEvaluate {
			return "project_does_not_evaluate"
		}
		return "source_unavailable"
	case errors.Is(err, hostdeploy.ErrNotDeployedByBrine):
		return "not_deployed_by_brine"
	case errors.Is(err, hostdeploy.ErrNeedsTakeOver):
		return "take_over_needs_review"
	case errors.Is(err, hostdeploy.ErrBroker), errors.Is(err, hostdeploy.ErrTakeOverLabel):
		return "broker_stack"
	case errors.Is(err, hostdeploy.ErrLegacySecret), errors.Is(err, hostdeploy.ErrQuarantined), errors.Is(err, hostdeploy.ErrNoQuarantine):
		// The dill program's gate and its quarantine refused these as admission.
		return "admission_denied"
	case errors.Is(err, hostdeploy.ErrRollbackRefused):
		return "rollback_unsupported"
	case errors.As(err, &refused):
		return "plan_refused"
	case errors.As(err, &secret):
		return "secrets_unavailable"
	case errors.Is(err, web.ErrHostVariables):
		return "variables_unavailable"
	case errors.Is(err, web.ErrHostEngine):
		return "engine_mismatch"
	case errors.Is(err, hosts.ErrNotConnected):
		return "host_unavailable"
	case errors.Is(err, hostdeploy.ErrNotDeployable):
		return "host_not_deployable"
	case errors.Is(err, hostdeploy.ErrActionUnavailable):
		return "action_unavailable"
	case errors.Is(err, hostdeploy.ErrRollbackUnsupported):
		return "rollback_unsupported"
	case errors.Is(err, hostdeploy.ErrNothingToRecover):
		return "nothing_to_recover"
	case errors.Is(err, hostdeploy.ErrConfirmStack):
		return "confirmation_mismatch"
	case errors.Is(err, hostdeploy.ErrUnreadable):
		return "deploy_state_unreadable"
	case errors.Is(err, hostdeploy.ErrEngineChanged):
		return "engine_changed"
	case errors.Is(err, store.ErrStackNotFound):
		return "admission_denied"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "host_unavailable"
	}
	return "deploy_refused"
}

// hostOutcome turns what Dill answered into the operation's words. It never
// reports more than Dill said: anything but a final outcome is unknown.
func hostOutcome(out hostdeploy.AutomateResult) (kind, outcome, effects, reason string) {
	unknown := func() (string, string, string, string) {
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
			return "operation.rejected", "unavailable", "none", rec.Reason
		}
		return "operation.rejected", "unavailable", "none", "target_declined"
	}
	return unknown()
}

// validateLocalAgent admits a plan, deploy or stop for a stack on this machine
// that runs through Brine's own agent. It is the host rules, plus what a stack
// here needs to be a stack of this target: the runner can resolve it.
func (d *webhookDispatcher) validateLocalAgent(ctx context.Context, t webhooks.Trigger) error {
	runner := d.s.agent.Dill()
	if runner == nil || runner.ResolveStack == nil {
		return webhooks.ErrUnsupported
	}
	st, err := d.findStack(ctx, t.StackID)
	if err != nil {
		return err
	}
	if st.Host != "" {
		log.Printf("webhooks: %s on stack %q refused: %s", t.Action, st.Name, HostStackAutomationReason)
		return webhooks.ErrHostStack
	}
	manual, err := d.manualIntentStacks()
	if err != nil {
		return err
	}
	if err := d.hostAdmits(st, t.Action, manual); err != nil {
		return err
	}
	return d.localAdmits(ctx, st, t.Action)
}
