package server

import (
	"context"
	"log"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// mayWait is whether a request of t waits for a job that holds it up, or to ask
// again after a "not now". A step of a run over a group is refused.
func mayWait(t webhooks.Trigger) bool {
	switch t.Action {
	case "deploy", "start", "stop", "restart", webhooks.ActionUpdate, webhooks.ActionAutoUpdate, webhooks.ActionGitPush:
		return !t.Step
	}
	return false
}

// hold has a request wait for what held it up: it is queued again once the runs
// in its way have ended, or in a while after a "not now", and keeps its ID and
// its operation until it has really ended.
func (d *webhookDispatcher) hold(ctx context.Context, st *store.Stack, t webhooks.Trigger, request webhooks.IncomingRequest, held *hostdeploy.HeldError, commit string) (webhooks.TriggerResult, error) {
	host, _ := d.s.deploys.Host(st)
	h := deploys.Held{Kind: deploys.HeldRequest, Host: host, Action: t.Action, For: triggerActor(t),
		Request: request.ID, Commit: commit, Asked: request.CreatedAt}.Over(held)
	if err := d.s.deploys.HoldWork(ctx, st, h); err != nil {
		return webhooks.TriggerResult{}, err
	}
	reason, job := webhooks.ReasonJobWaiting, h.Job()
	if held.NotNow {
		reason = webhooks.ReasonNotNow
		log.Printf("webhooks: %s on stack %q was told not now", t.Action, st.Name)
	} else {
		log.Printf("webhooks: %s on stack %q waits for job %q", t.Action, st.Name, job)
	}
	return webhooks.TriggerResult{Status: webhooks.StatusWaiting, Reason: reason, Job: job, OperationID: request.ID}, nil
}
