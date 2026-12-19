package server

import (
	"context"
	"errors"
	"log"
	"slices"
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

// hostActions are what automation can do on a host. Stop is offered when the
// host lists it; start and restart come with the host's own actions.
func hostActions(st *store.Stack, git, stop bool) []string {
	out := []string{"plan"}
	if st.Git != nil && git {
		out = append(out, "git-sync")
	}
	out = append(out, "deploy")
	if stop {
		out = append(out, "stop")
	}
	return out
}

// hostStack returns the stack of a trigger when the trigger still matches the
// host the stack deploys to.
func (d *webhookDispatcher) hostStack(ctx context.Context, t webhooks.Trigger) (*store.Stack, error) {
	if d.s.web == nil || !d.s.web.HostDeployReady() {
		return nil, webhooks.ErrUnsupported
	}
	st, err := d.findStack(ctx, t.StackID)
	if err != nil {
		return nil, err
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
	// Whether the host lists stop is checked when it runs, not here: admission
	// does not call the host.
	if !slices.Contains(hostActions(st, d.s.git != nil, true), t.Action) {
		return webhooks.ErrUnsupported
	}
	if st.RemoteGit != nil {
		return webhooks.ErrUnsupported
	}
	intents, ok := d.s.store.(store.ManualDeploymentStore)
	if !ok {
		return webhooks.ErrUnsupported
	}
	rows, err := intents.ListManualIntents()
	if err != nil {
		return webhooks.ErrUnsupported
	}
	for _, row := range rows {
		if row.Stack == st.Name {
			return webhooks.ErrUnsupported
		}
	}
	return nil
}

// hostOption lists what a stack's host target offers, or nothing.
func (d *webhookDispatcher) hostOption(ctx context.Context, st *store.Stack, id string) (web.WebhookOption, bool) {
	if st.Host == "" || id == "" {
		return web.WebhookOption{}, false
	}
	t := webhooks.Trigger{StackID: id, TargetID: hostTargetID(st.Host), Action: "plan"}
	if d.validateHost(ctx, t) != nil {
		return web.WebhookOption{}, false
	}
	// Only what the host lists is offered. If it cannot be asked, stop is left out.
	askCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	listed, err := d.s.web.HostActions(askCtx, st.Host)
	cancel()
	stop := err == nil && slices.Contains(listed, hostdeploy.ActionStop)
	return web.WebhookOption{StackID: id, StackName: st.Name, TargetID: t.TargetID, TargetName: d.s.web.HostName(st.Host), Actions: hostActions(st, d.s.git != nil, stop)}, true
}

func (d *webhookDispatcher) executeHost(ctx context.Context, t webhooks.Trigger, request webhooks.IncomingRequest) webhooks.TriggerResult {
	result := webhooks.TriggerResult{Status: "rejected", Reason: "admission_denied", OperationID: request.ID}
	st, lookupErr := d.hostStack(ctx, t)
	source, name, hostName := "unknown", "", ""
	if lookupErr == nil {
		name, source = st.Name, "workspace"
		if st.Git != nil {
			source = "git"
		}
		hostName = d.s.web.HostName(st.Host)
	} else if cur, err := d.findStack(ctx, t.StackID); err == nil {
		name = cur.Name
	}
	op, err := d.s.webhooks.BeginOperation(ctx, webhooks.Event{ID: request.ID, Stack: webhooks.Resource{ID: t.StackID, Name: name, Kind: "stack"}, Source: webhooks.Resource{Kind: source}, Target: webhooks.Resource{ID: t.TargetID, Name: hostName, Kind: "host"}, Action: t.Action})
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
	if t.Action == "git-sync" {
		// The operation is already open, so the pull does not open another.
		ctx = context.WithValue(ctx, webhookObservedOperationKey{}, true)
		return d.gitSync(ctx, st, op, request, finish, &result)
	}
	action := hostdeploy.ActionUp
	if t.Action == "stop" {
		action = hostdeploy.ActionStop
	}
	out, err := d.s.web.AutomateHostDeploy(ctx, st.Name, "webhook: "+t.Name, action, t.Action != "plan", func() error {
		if e := op.Started(ctx); e != nil {
			return errHostHistory
		}
		return nil
	})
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
	finish(kind, outcome, effects, reason)
	return result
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
	case errors.Is(err, web.ErrHostSource):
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
	switch rec.Outcome {
	case hostdeploy.OutcomeSucceeded:
		return "operation.completed", "success", "unknown", ""
	case hostdeploy.OutcomeFailed:
		return "operation.completed", "failure", "unknown", "execution_failed"
	case hostdeploy.OutcomeCancelled:
		return "operation.completed", "failure", "unknown", "cancelled"
	case hostdeploy.OutcomeDeclined:
		return "operation.rejected", "unavailable", "none", "target_declined"
	}
	return unknown()
}
