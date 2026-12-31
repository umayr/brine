package web

import (
	"context"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// underWay is what a record's action is doing while it runs, after the stack's
// name: "deploying".
func underWay(rec *hostdeploy.Record) string {
	if job, _ := rec.Job(); job != "" {
		if rec.ActionName() == hostdeploy.ActionJobStart {
			return "starting job " + job
		}
		return "running " + job
	}
	return map[hostdeploy.Action]string{
		hostdeploy.ActionUpdate: "updating", hostdeploy.ActionStart: "starting", hostdeploy.ActionStop: "stopping",
		hostdeploy.ActionRestart: "restarting", hostdeploy.ActionDown: "going down", hostdeploy.ActionTeardown: "being removed",
		hostdeploy.ActionRecover: "recovering", hostdeploy.ActionUp: "deploying", hostdeploy.ActionSave: "backing up",
	}[rec.ActionName()]
}

// lastHostAttempt is the newest deploy record of the stack on one host that did
// not end cleanly, or nil when there is none or the records cannot be read. A
// request still waiting for Dill's answer counts: its outcome is not known yet.
// A request is named until something later succeeds, and one that is still
// unresolved stays.
func (h *stackPages) lastHostAttempt(ctx context.Context, stack store.StackID, on string) *hostdeploy.Record {
	recs, err := h.Deploys.SeenRecords(ctx, stack)
	if err != nil {
		return nil
	}
	// A save that succeeded changed nothing, so it supersedes only a save.
	var succeeded, saved time.Time
	var ended []*hostdeploy.Record
	for _, rec := range recs {
		if rec.Host != on || rec.State == hostdeploy.StateReviewed {
			continue
		}
		last := &succeeded
		if rec.ActionName() == hostdeploy.ActionSave {
			last = &saved
		}
		if rec.Outcome != hostdeploy.OutcomeSucceeded || rec.Fenced {
			ended = append(ended, rec)
		} else if at := rec.Sent(); at.After(*last) {
			*last = at
		}
	}
	var newest *hostdeploy.Record
	for _, rec := range ended {
		over := succeeded
		if rec.ActionName() == hostdeploy.ActionSave && saved.After(over) {
			over = saved
		}
		// What someone still has to settle stays named.
		if (rec.Unresolved() || !over.After(rec.Sent())) && (newest == nil || rec.Sent().After(newest.Sent())) {
			newest = rec
		}
	}
	return newest
}
