package server

import (
	"context"
	"log"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// mayWait is whether a request of t waits for a job that holds it up. A step of
// a run over a group is refused, as a backup job is.
func mayWait(t webhooks.Trigger) bool {
	switch t.Action {
	case "deploy", "start", "stop", "restart", webhooks.ActionUpdate, webhooks.ActionAutoUpdate, webhooks.ActionGitPush:
		return !t.Step
	}
	return t.SavesData() && !t.Step
}

// hold has a request wait for the runs that hold it up: it is queued again once
// they have ended, and keeps its ID and its operation until it has really ended.
func (d *webhookDispatcher) hold(ctx context.Context, st *store.Stack, t webhooks.Trigger, request webhooks.IncomingRequest, runs []hostdeploy.HeldRun, commit string) (webhooks.TriggerResult, error) {
	host, _ := d.s.deploys.Host(st)
	h := deploys.Held{Kind: deploys.HeldRequest, Host: host, Action: t.Action, For: triggerActor(t),
		Request: request.ID, Commit: commit, Runs: runs, Asked: request.CreatedAt}
	if err := d.s.deploys.HoldWork(ctx, st, h, t.SavesData()); err != nil {
		return webhooks.TriggerResult{}, err
	}
	job := h.Job()
	log.Printf("webhooks: %s on stack %q waits for job %q", t.Action, st.Name, job)
	return webhooks.TriggerResult{Status: webhooks.StatusWaiting, Reason: webhooks.ReasonJobWaiting, Job: job, OperationID: request.ID}, nil
}
