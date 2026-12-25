package server

import (
	"context"
	"errors"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/webhooks"
)

var (
	_ webhooks.Settler     = (*webhookDispatcher)(nil)
	_ webhooks.BusyChecker = (*webhookDispatcher)(nil)

	_ webhooks.UpdateChooser = (*webhookDispatcher)(nil)
)

// DueUpdates is what the last check of the rule's stack offers it. A stack that
// is gone, or deploys elsewhere now, has none.
func (d *webhookDispatcher) DueUpdates(ctx context.Context, t webhooks.Trigger) []webhooks.UpdateChange {
	st, err := d.hostStack(ctx, t)
	if err != nil {
		return nil
	}
	return d.s.deploys.Offers(st, t).Due
}

// settleRule ends the change of recipe of an update rule's request, whose deploy
// rec is. It may run twice.
func (d *webhookDispatcher) settleRule(ctx context.Context, t webhooks.Trigger, r webhooks.IncomingRequest, rec *hostdeploy.Record) {
	if t.Action == webhooks.ActionAutoUpdate && r.Change != nil {
		d.s.deploys.SettleRuleUpdate(ctx, rec, *r.Change)
	}
}

// Busy reports work of anyone's on the trigger's stack that ends by itself. A
// stack that cannot be found is left for the run to refuse.
func (d *webhookDispatcher) Busy(ctx context.Context, t webhooks.Trigger) bool {
	// Set before the workers start; with no deploys there is nothing to wait for.
	if t.Action == "git-sync" || d.s.deploys == nil {
		return false
	}
	st, err := d.findStack(ctx, t.StackID)
	return err == nil && d.s.deploys.Requests.Occupied(st.Name, st.CreatedAt)
}

// webhookRequestKey carries the incoming request's ID to the deploy it sends,
// whose ID the request then notes.
type webhookRequestKey struct{}

// sentResult is a request whose deploy has no final answer yet, or ok false
// when it has one, or nothing was sent.
func sentResult(stack string, out hostdeploy.AutomateResult) (webhooks.TriggerResult, bool) {
	if !out.Sent || out.Record == nil || out.Record.Final() {
		return webhooks.TriggerResult{}, false
	}
	return webhooks.TriggerResult{Status: webhooks.StatusSent, Deploy: &webhooks.DeployRef{Stack: stack, ID: out.Record.RequestID}}, true
}

// recordResult is a sent deploy's end in a request's words.
func recordResult(rec *hostdeploy.Record) (result webhooks.TriggerResult, kind string, outcome webhooks.Outcome, effects, reason string) {
	kind, outcome, effects, reason = hostOutcome(hostdeploy.AutomateResult{Record: rec})
	result = webhooks.TriggerResult{Status: "completed", Outcome: outcome, Reason: reason}
	switch kind {
	case "operation.rejected":
		result.Status = "rejected"
	case "operation.outcome_unknown":
		result.Status, result.Outcome = "unknown", "unknown"
	}
	return result, kind, outcome, effects, reason
}

// Settled reads the record of the deploy a request sent. One that is missing or
// cannot be read settles nothing.
func (d *webhookDispatcher) Settled(r webhooks.IncomingRequest) bool {
	if d.s.deploys == nil {
		return false
	}
	rec, err := d.s.deploys.Requests.Store.Load(r.Deploy.Stack, r.Deploy.ID)
	return err == nil && !rec.Unresolved()
}

// Settle waits for the deploy a request sent and says what its record says of
// it. It sends nothing.
func (d *webhookDispatcher) Settle(ctx context.Context, t webhooks.Trigger, r webhooks.IncomingRequest) (webhooks.TriggerResult, bool) {
	// Without a deploy service its records cannot be read: it stays running.
	if d.s.deploys == nil {
		return webhooks.TriggerResult{}, false
	}
	rec, err := d.s.deploys.Requests.Await(ctx, r.Deploy.Stack, r.Deploy.ID)
	if err != nil {
		return webhooks.TriggerResult{}, false
	}
	d.settleRule(ctx, t, r, rec)
	result, kind, outcome, effects, reason := recordResult(rec)
	result.OperationID = r.ID
	// A push has no operation of its own: the deploy's is journaled as any is.
	if t.Action == webhooks.ActionGitPush {
		return result, true
	}
	op := d.s.webhooks.ResumeOperation(r.ID)
	op.Report(eventVersion(rec), eventSnapshots(rec))
	for {
		save, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err = op.Finish(save, kind, outcome, effects, reason)
		cancel()
		// Already finished, or never begun: there is nothing to add to it.
		if err == nil || errors.Is(err, webhooks.ErrConflict) || errors.Is(err, webhooks.ErrNotFound) {
			return result, true
		}
		select {
		case <-ctx.Done():
			return webhooks.TriggerResult{}, false
		case <-time.After(5 * time.Second):
		}
	}
}
