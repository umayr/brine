package web

import (
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
)

// lastAttempt is the newest deploy record of a stack that did not end cleanly,
// as the stack's page shows it.
type lastAttempt struct {
	Action string
	// Tone (err|unknown) and Label are the short form of the outcome.
	Tone, Label string
	started     time.Time
	record      *hostdeploy.Record
}

// recordAction is a record's action as the pages name it, with the job's name.
func recordAction(rec *hostdeploy.Record) string {
	if what := earlierWhat(rec); what != "" {
		return "deploy of " + what
	}
	if choice := rec.Recover(); choice != "" {
		return "recover " + choice
	}
	if job, _ := rec.Job(); job != "" {
		return "job " + job
	}
	return rec.ActionName()
}

// lastHostAttempt is the newest deploy record of host for the stack that did not
// end cleanly, or nil when there is none or the records cannot be read. A
// request still waiting for Dill's answer counts: its outcome is not known yet.
// A request is named until something later succeeds, and one that is still
// unresolved stays.
func (h *Handler) lastHostAttempt(stack, host string) *lastAttempt {
	recs, err := h.ownRecords(stack)
	if err != nil {
		return nil
	}
	var succeeded time.Time
	var ended []*hostdeploy.Record
	for _, rec := range recs {
		if rec.Host != host || rec.State == hostdeploy.StateReviewed {
			continue
		}
		if rec.Outcome != hostdeploy.OutcomeSucceeded || rec.Fenced {
			ended = append(ended, rec)
		} else if at := sentAt(rec); at.After(succeeded) {
			succeeded = at
		}
	}
	var newest *lastAttempt
	for _, rec := range ended {
		started := sentAt(rec)
		// What someone still has to settle stays named.
		if !rec.Unresolved() && succeeded.After(started) {
			continue
		}
		row := &lastAttempt{Action: recordAction(rec), started: started, record: rec}
		switch {
		case rec.Fenced:
			row.Tone, row.Label = "err", "fenced"
		case rec.Outcome == "" || rec.Outcome == hostdeploy.OutcomeRunning:
			row.Tone, row.Label = "unknown", "no outcome yet"
		case rec.Outcome == hostdeploy.OutcomeUnknown:
			row.Tone, row.Label = "unknown", "outcome unknown"
		case rec.RollbackState() == hostdeploy.RolledBack:
			row.Tone, row.Label = "err", rec.Outcome+", previous containers restored"
		default: // failed, declined, cancelled: Dill's word
			row.Tone, row.Label = "err", rec.Outcome
		}
		if newest == nil || row.started.After(newest.started) {
			newest = row
		}
	}
	return newest
}
