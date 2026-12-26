package web

import (
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

// lastAttempt is the newest deploy record of a stack that did not end cleanly,
// as the stack's page shows it.
type lastAttempt struct {
	Action  string
	Tone    string // err or unknown
	started time.Time
	record  *hostdeploy.Record
}

// recordAction is a record's action as the pages name it, with the job's name.
func recordAction(rec *hostdeploy.Record) string {
	if what := earlierWhat(rec); what != "" {
		return "deploy of " + what
	}
	if choice := rec.Recover(); choice != "" {
		return "recover " + string(choice)
	}
	if job, _ := rec.Job(); job != "" {
		return "job " + job
	}
	return string(rec.ActionName())
}

// underWay is what a record's action is doing while it runs, after the stack's
// name: "deploying".
func underWay(rec *hostdeploy.Record) string {
	if job, _ := rec.Job(); job != "" {
		return "running " + job
	}
	return map[hostdeploy.Action]string{
		hostdeploy.ActionUpdate: "updating", hostdeploy.ActionStart: "starting", hostdeploy.ActionStop: "stopping",
		hostdeploy.ActionRestart: "restarting", hostdeploy.ActionDown: "going down", hostdeploy.ActionTeardown: "being removed",
		hostdeploy.ActionRecover: "recovering", hostdeploy.ActionUp: "deploying",
	}[rec.ActionName()]
}

// lastHostAttempt is the newest deploy record of host for the stack that did not
// end cleanly, or nil when there is none or the records cannot be read. A
// request still waiting for Dill's answer counts: its outcome is not known yet.
// A request is named until something later succeeds, and one that is still
// unresolved stays.
func (h *stackPages) lastHostAttempt(stack, host string) *lastAttempt {
	recs, err := h.Deploys.Records(stack)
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
		} else if at := rec.Sent(); at.After(succeeded) {
			succeeded = at
		}
	}
	var newest *lastAttempt
	for _, rec := range ended {
		started := rec.Sent()
		// What someone still has to settle stays named.
		if !rec.Unresolved() && succeeded.After(started) {
			continue
		}
		row := &lastAttempt{Action: recordAction(rec), Tone: "err", started: started, record: rec}
		if !rec.Fenced && slices.Contains([]hostdeploy.Outcome{"", hostdeploy.OutcomeRunning, hostdeploy.OutcomeUnknown}, rec.Outcome) {
			row.Tone = "unknown"
		}
		if newest == nil || row.started.After(newest.started) {
			newest = row
		}
	}
	return newest
}

// outcomeWords is how a request that was sent ended, such as "Deploy declined",
// in the same words on every page.
func outcomeWords(rec *hostdeploy.Record) string {
	action := capitalize(actionWord(recordAction(rec)))
	switch {
	case rec.Fenced:
		return action + " never ran (fenced)"
	case rec.Outcome == "" || rec.Outcome == hostdeploy.OutcomeRunning:
		return action + " has no outcome yet"
	case rec.Outcome == hostdeploy.OutcomeUnknown:
		return action + " outcome unknown"
	case rec.RollbackState() == hostdeploy.RolledBack:
		return action + " " + string(rec.Outcome) + ", previous containers restored"
	case rec.Outcome == hostdeploy.OutcomeFailed && slices.ContainsFunc(hostdeploy.ResultOf(rec).GetResources(), func(r *agentapi.ResourceResult) bool {
		return r.GetState() == "done" && r.GetVerb() != "pull"
	}):
		return action + " failed, partly done"
	}
	return action + " " + string(rec.Outcome) // failed, declined, cancelled: Dill's word
}

// outcomeReason is why a request ended without success: what the host said of
// it, or of the first check or resource that failed. A reason it gave only as a
// code is not repeated here; the request's record has it.
func outcomeReason(rec *hostdeploy.Record) string {
	switch rec.RollbackState() {
	case hostdeploy.RolledBack:
		return rolledBackNote(rec)
	case hostdeploy.RollbackUncertain:
		return rollbackUncertainNote(rec)
	}
	if rec.Outcome == hostdeploy.OutcomeUnknown {
		return "The host cannot tell what happened on the engine. Inspect it before trying again."
	}
	if hostdeploy.HeldByRemoval(rec) {
		return HeldByRemovalNote
	}
	res := hostdeploy.ResultOf(rec)
	said := res.GetDetail()
	for _, c := range res.GetChecks() {
		if said == "" && c.GetStatus() == "failed" {
			said = checkLines([]*agentapi.PlanCheck{c})[0]
		}
	}
	for _, r := range res.GetResources() {
		if said == "" && r.GetState() == "failed" && r.GetDetail() != "" {
			said = r.GetResource().GetKind() + " " + r.GetResource().GetName() + ": " + r.GetDetail()
		}
	}
	switch {
	case said != "":
		return strings.TrimSuffix(sentence(said), ".") + "."
	case refusalSentences[string(rec.Reason)] != "":
		return refusalSentences[string(rec.Reason)]
	case rec.Outcome == hostdeploy.OutcomeDeclined:
		return "The host refused the request before changing anything."
	}
	return "The host did not say why in words. Inspect the stack before trying again."
}
