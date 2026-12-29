package web

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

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
	return plainAction(rec.ActionName())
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
		hostdeploy.ActionRecover: "recovering", hostdeploy.ActionUp: "deploying", hostdeploy.ActionSave: "backing up",
	}[rec.ActionName()]
}

// lastHostAttempt is the newest deploy record of the stack on one host that did
// not end cleanly, or nil when there is none or the records cannot be read. A
// request still waiting for Dill's answer counts: its outcome is not known yet.
// A request is named until something later succeeds, and one that is still
// unresolved stays.
func (h *stackPages) lastHostAttempt(stack store.StackID, on string) *hostdeploy.Record {
	recs, err := h.Deploys.Records(stack)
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

// outcomeWords is how a request that was sent ended, such as "Deploy failed,
// nothing changed", in the same words on every page. What follows the comma is
// what is known to be true of the stack since.
func outcomeWords(rec *hostdeploy.Record) string {
	words := capitalize(actionWord(recordAction(rec)))
	switch rec.Outcome {
	case "", hostdeploy.OutcomeRunning, hostdeploy.OutcomeUnknown:
		if rec.Fenced {
			return words + " never arrived"
		}
		return words + " outcome unknown"
	case hostdeploy.OutcomeCancelled:
		words += " cancelled"
	default:
		words += " failed"
	}
	if left := whatIsLeft(rec); left != "" {
		words += ", " + left
	}
	return words
}

// whatIsLeft is what a request that failed or was cancelled left, or "" when the
// host did not say enough to tell.
func whatIsLeft(rec *hostdeploy.Record) string {
	if rec.RollbackState() == hostdeploy.RolledBack {
		return "rolled back"
	}
	if rec.Outcome == hostdeploy.OutcomeDeclined {
		return "nothing changed"
	}
	course := courseOf(rec)
	if of := course.Failed.Of; of != "" && rec.ActionName() != hostdeploy.ActionJob {
		switch cause := host.Reason(course.Cause); {
		case course.Failed.Kind == string(host.StepCheck):
			return "check " + of + " failed"
		case course.Failed.Kind == string(host.StepJob):
			return "job " + of + " failed"
		case cause == host.ReasonExited || cause == host.ReasonOutOfMemory:
			return of + " crashed"
		case course.Failed.Kind == string(host.StepHealth):
			return of + " not healthy"
		}
	}
	touched, done := false, false
	for _, r := range hostdeploy.ResultOf(rec).GetResources() {
		// Of a save only its saves count: a service started again is as it was.
		if r.GetVerb() == "pull" || rec.ActionName() == hostdeploy.ActionSave && r.GetResource().GetKind() != "snapshot" {
			continue
		}
		switch host.ResourceState(r.GetState()) {
		case host.ResourceDone:
			touched, done = true, true
		case host.ResourceNotAttempted, host.ResourceKept, host.ResourceSkipped, host.ResourceNotNeeded:
		default:
			touched = true
		}
	}
	early := []string{string(host.StepChecking), string(host.StepPulling)}
	switch n := len(course.Steps); {
	case done:
		return "partly done"
	case !touched && n > 0 && slices.Contains(early, course.Steps[n-1].Kind):
		return "nothing changed"
	}
	return ""
}

// OutcomeReason is why a request ended without success: what the host said of
// it, or of the first check, resource or step that failed. A reason it gave only as a
// code is not repeated here; the request's record has it.
func OutcomeReason(rec *hostdeploy.Record) string {
	switch rec.RollbackState() {
	case hostdeploy.RolledBack:
		return strings.TrimSpace(cmp.Or(courseOf(rec).Reason, restoredReason(rec)) + " " + rolledBackNote(rec))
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
		if said == "" && c.GetStatus() == string(host.CheckFail) {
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
	return cmp.Or(courseOf(rec).Reason, noReason)
}

// noReason is said when the host said nothing of why.
const noReason = "No reason was given."

// restoredReason is what the host said of the failure that had it put a
// container back, or "". Dill puts it in that container's detail, between words
// that rolledBackNote already says.
func restoredReason(rec *hostdeploy.Record) string {
	// Of a take-over the container's detail says where it is, and the result's why.
	if len(rec.TakesOver()) > 0 {
		said, _, _ := strings.Cut(hostdeploy.ResultOf(rec).GetDetail(), "; rolled back: ")
		if said != "" {
			return strings.TrimSuffix(sentence(said), ".") + "."
		}
	}
	for _, r := range hostdeploy.ResultOf(rec).GetResources() {
		if said, ok := strings.CutPrefix(r.GetDetail(), "the previous container is back: "); ok {
			said, _, _ = strings.Cut(said, "; rolled back: ")
			return strings.TrimSuffix(sentence(said), ".") + "."
		}
	}
	return ""
}
