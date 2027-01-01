package findings

// The words of a request that was sent and of a time gone by, the same on every
// page.

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

// RecordAction is a record's action as the pages name it, with the job's name.
func RecordAction(rec *hostdeploy.Record) string {
	if what := EarlierWhat(rec); what != "" {
		return "deploy of " + what
	}
	if choice := rec.Recover(); choice != "" {
		return "recover " + string(choice)
	}
	if job, _ := rec.Job(); job != "" {
		// A start says nothing of how the job's run goes.
		if rec.ActionName() == hostdeploy.ActionJobStart {
			return "start of job " + job
		}
		return "job " + job
	}
	if rec.ActionName() == hostdeploy.ActionSave {
		return "backup"
	}
	return string(rec.ActionName())
}

// ActionWord is a recorded action in plain words.
func ActionWord(action string) string {
	switch {
	case action == string(hostdeploy.ActionUp):
		return "deploy"
	case strings.HasPrefix(action, "recover "):
		return "recovery"
	}
	return action
}

// EarlierStamp is how EarlierWhat writes a time: pages show it as they show
// other times (dated), and the API gives it as it is.
const EarlierStamp = "2006-01-02 15:04 UTC"

// EarlierWhat names the version a deploy went back to: its revision, or when
// the deploy that first ran it was made. It is empty for any other request.
func EarlierWhat(rec *hostdeploy.Record) string {
	switch {
	case rec.GoBack == "":
		return ""
	case rec.Revision != "":
		return "revision " + rec.Revision
	case rec.GoBackFrom != nil:
		return "the version deployed " + rec.GoBackFrom.UTC().Format(EarlierStamp)
	}
	return "an earlier version"
}

// OutcomeWords is how a request that was sent ended, such as "Deploy failed,
// nothing changed", in the same words on every page. What follows the comma is
// what is known to be true of the stack since.
func OutcomeWords(rec *hostdeploy.Record) string {
	words := Capitalize(ActionWord(RecordAction(rec)))
	switch rec.Outcome {
	case "", hostdeploy.OutcomeRunning, hostdeploy.OutcomeUnknown:
		if rec.Fenced {
			return words + " never arrived"
		}
		return words + " outcome unknown"
	case hostdeploy.OutcomeCancelled:
		words += " cancelled"
	default:
		// A "not now" is no failure.
		if rec.NotNowDeclined() != nil {
			words += " not done"
		} else {
			words += " failed"
		}
	}
	if left := WhatIsLeft(rec); left != "" {
		words += ", " + left
	}
	return words
}

// WhatIsLeft is what a request that failed or was cancelled left, or "" when the
// host did not say enough to tell.
func WhatIsLeft(rec *hostdeploy.Record) string {
	if rec.RollbackState() == hostdeploy.RolledBack {
		return "rolled back"
	}
	if rec.Outcome == hostdeploy.OutcomeDeclined || rec.FailedBeforeStop() != nil {
		return "nothing changed"
	}
	steps := sentSteps(rec)
	if failed := FailedStep(steps); failed != nil && !hostdeploy.IsJob(rec.ActionName()) {
		if of := StepName(failed.GetResource()); of != "" {
			switch cause := host.Reason(failed.GetCause()); {
			case failed.GetKind() == string(host.StepCheck):
				return "check " + of + " failed"
			case failed.GetKind() == string(host.StepJob) || failed.GetKind() == string(host.StepExec):
				return "job " + of + " failed"
			case cause == host.ReasonExited || cause == host.ReasonOutOfMemory:
				return of + " crashed"
			case failed.GetKind() == string(host.StepHealth):
				return of + " not healthy"
			}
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
	switch n := len(steps); {
	case done:
		return "partly done"
	case !touched && n > 0 && slices.Contains(early, steps[n-1].GetKind()):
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
		return strings.TrimSpace(cmp.Or(failedReason(rec), restoredReason(rec)) + " " + RolledBackNote(rec))
	case hostdeploy.RollbackUncertain:
		return RollbackUncertainNote(rec)
	}
	if rec.Outcome == hostdeploy.OutcomeUnknown {
		return "The host cannot tell what happened on the engine. Inspect it before trying again."
	}
	if hostdeploy.HeldByRemoval(rec) {
		return HeldByRemovalNote
	}
	if held := rec.JobsDeclined(); held != nil && len(held.Runs) > 0 {
		return held.Error() + " Nothing was changed."
	}
	if held := rec.NotNowDeclined(); held != nil {
		return held.Error() + " Nothing was changed."
	}
	res := hostdeploy.ResultOf(rec)
	said := res.GetDetail()
	for _, c := range res.GetChecks() {
		if said == "" && c.GetStatus() == string(host.CheckFail) {
			said = CheckLines([]*agentapi.PlanCheck{c})[0]
		}
	}
	for _, r := range res.GetResources() {
		if said == "" && r.GetState() == "failed" && r.GetDetail() != "" {
			said = r.GetDetail()
			// The host names a job in its own words already.
			if what := r.GetResource().GetKind() + " " + r.GetResource().GetName(); !strings.HasPrefix(said, what+" ") {
				said = what + ": " + said
			}
		}
	}
	switch {
	case said != "":
		return strings.TrimSuffix(Sentence(said), ".") + "."
	case RefusalSentences[string(rec.Reason)] != "":
		return RefusalSentences[string(rec.Reason)]
	case rec.Outcome == hostdeploy.OutcomeDeclined:
		return "The host refused the request before changing anything."
	}
	return cmp.Or(failedReason(rec), NoReason)
}

// sentSteps are the steps the host told of a request that was sent.
func sentSteps(rec *hostdeploy.Record) []*agentapi.DeployStep {
	if rec.State == hostdeploy.StateReviewed {
		return nil
	}
	return hostdeploy.ResultOf(rec).GetSteps()
}

// FailedStep is the step that says why a request failed, or nil: the first that
// failed and names a cause, or else the last that failed.
func FailedStep(steps []*agentapi.DeployStep) (out *agentapi.DeployStep) {
	for _, s := range steps {
		if out.GetCause() == "" && s.GetState() == string(host.StepFailed) {
			out = s
		}
	}
	return out
}

// StepName is the service a step is about, or else the thing.
func StepName(r *agentapi.DeployResource) string { return cmp.Or(r.GetService(), r.GetName()) }

// failedReason is FailedWords of the request's failed step, or "".
func failedReason(rec *hostdeploy.Record) string {
	s := FailedStep(sentSteps(rec))
	if s == nil {
		return ""
	}
	said := FailedWords(s, StepName(s.GetResource()))
	// Of a job run it is a service that the job needs, and the job is as it was.
	if kind := host.StepKind(s.GetKind()); said != "" && hostdeploy.IsJob(rec.ActionName()) && (kind == host.StepHealth || kind == host.StepWaiting) {
		if host.Reason(s.GetCause()) == host.ReasonExited {
			said = Sentence(StepName(s.GetResource())) + " is stopped."
		}
		said += " The job was not started."
	}
	return said
}

// NoReason is said when the host said nothing of why.
const NoReason = "No reason was given."

// restoredReason is what the host said of the failure that had it put a
// container back, or "". Dill puts it in that container's detail, between words
// that RolledBackNote already says.
func restoredReason(rec *hostdeploy.Record) string {
	// Of a take-over the container's detail says where it is, and the result's why.
	if len(rec.TakesOver()) > 0 {
		said, _, _ := strings.Cut(hostdeploy.ResultOf(rec).GetDetail(), "; rolled back: ")
		if said != "" {
			return strings.TrimSuffix(Sentence(said), ".") + "."
		}
	}
	for _, r := range hostdeploy.ResultOf(rec).GetResources() {
		if said, ok := strings.CutPrefix(r.GetDetail(), "the previous container is back: "); ok {
			said, _, _ = strings.Cut(said, "; rolled back: ")
			return strings.TrimSuffix(Sentence(said), ".") + "."
		}
	}
	return ""
}

// RolledBackNote says what a request with rollback left when the previous
// containers are back.
func RolledBackNote(rec *hostdeploy.Record) string {
	what := "failed"
	if rec.Outcome == hostdeploy.OutcomeCancelled {
		what = "was cancelled"
	}
	if len(rec.TakesOver()) > 0 {
		return "The take-over " + what + " and the old containers are back, running as before. Data is not restored: what the new ones wrote stays."
	}
	return "The update " + what + " and the previous containers are back. Data is not restored: what the new version wrote stays."
}

// RollbackUncertainNote says what a request with rollback left when its outcome
// is unknown. There are previous containers to speak of only when it was to
// replace some.
func RollbackUncertainNote(rec *hostdeploy.Record) string {
	if !rec.Replaces() {
		return "The outcome is unknown: the host cannot tell what happened on the engine. Inspect the containers."
	}
	if len(rec.TakesOver()) > 0 {
		return "The outcome is unknown: the host cannot tell whether the old containers are all back. Look at what each container's line says, then on the host."
	}
	note := "The outcome is unknown: the host cannot tell whether the previous containers are all back. Data is not restored. Inspect the containers."
	if rec.RootlessPodman {
		note += " On rootless Podman, AppArmor can cause this by reporting a failed clean-up although the containers are back."
	}
	return note
}

// RefusalSentences say what a refusal of Dill's means where its reason alone
// does not tell an operator what to do.
var RefusalSentences = map[string]string{
	"secret_files_unsupported": "Secret files need a rootful engine without user-namespace remapping; this engine is rootless or remapped.",
	"secret_file_unavailable":  "A secret file this stack needs cannot be used on the host. Give each secret a source in the stack's Secrets panel, a provider binding or a typed value, or fix each file named on the host as its status says, then plan again.",
	"secret_file_external":     "A secret file on the host was not written by Dill, so Dill will not replace it. Move or delete that file on the host, then plan again.",
	"secret_unavailable":       "The stack file needs secret configuration or a secret source that is not available on the host.",
	"update_interrupted":       "An update of this stack was interrupted before it could put the previous containers back or remove them. Recover it by choosing which containers to keep.",
	"data_unknown":             "A restore left the data of a service unknown, so it is not started. Choose a way on, here or at the top of the stack page.",
	"snapshot_failed":          "A save failed or an earlier one may still be running, so the service was not replaced. If there is nothing worth saving, as after its volume was deleted, the review can skip the save.",
	"job_required":             "A job this needs has not run successfully yet. Run it, then plan again.",
	// A start of the job itself and a deploy that may not stop it say this.
	"job_running": "A job of this stack runs or waits to. Try again once its run has ended.",
}

// CheckLines are checks as sentences, for notices and the API.
func CheckLines(checks []*agentapi.PlanCheck) []string {
	var out []string
	for _, c := range checks {
		line := strings.TrimSpace(c.GetResource().GetKind()+" "+c.GetResource().GetName()) + ": " + c.GetDetail()
		if c.GetRemedy() != "" {
			line += " (" + c.GetRemedy() + ")"
		}
		out = append(out, line)
	}
	return out
}

// Sentence starts s with a capital letter.
func Sentence(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if size == 0 || unicode.IsUpper(r) {
		return s
	}
	return string(unicode.ToUpper(r)) + s[size:]
}

// Capitalize is Sentence for a word of any case.
func Capitalize(s string) string {
	if s == "" {
		return s
	}
	first, size := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(first)) + s[size:]
}

// FailedWords is why a step failed, or "" when its cause says no more than that
// it did.
func FailedWords(s *agentapi.DeployStep, name string) string {
	switch cause := host.Reason(s.GetCause()); {
	case s.GetKind() == string(host.StepCheck):
		return "Check " + name + " failed."
	case cause == host.ReasonOutOfMemory:
		return Sentence(name) + " ran out of memory and was killed."
	case cause == host.ReasonExited && s.ExitCode == nil:
		return Sentence(name) + " ended by itself."
	case cause == host.ReasonExited && s.GetExitCode() == 137:
		return Sentence(name) + " was killed (exit code 137)."
	case cause == host.ReasonExited:
		return fmt.Sprintf("%s ended with exit code %d.", Sentence(name), s.GetExitCode())
	case cause == host.ReasonUnhealthy:
		return "The health check of " + name + " failed."
	case cause == host.ReasonTimeout && s.GetKind() == string(host.StepHealth):
		return Sentence(name) + " was not healthy in time."
	case cause == host.ReasonTimeout:
		return Sentence(name) + " was not up in time."
	case cause == host.ReasonImageUnavailable:
		return "The image " + name + " could not be pulled."
	}
	return ""
}

// ReasonWords are the few words of why a run failed.
func ReasonWords(reason host.Reason) string {
	switch reason {
	case "":
		return ""
	case host.ReasonExited:
		return "exited"
	case host.ReasonTimeout:
		return "timed out"
	case host.ReasonOutOfMemory:
		return "out of memory"
	case host.ReasonImageUnavailable:
		return "image not pulled"
	case host.ReasonSecretFileUnavailable:
		return "secret file not readable"
	case host.ReasonJobFailed:
		return "a job it needs failed"
	case host.ReasonUnhealthy:
		return "a service it needs is unhealthy"
	case host.ReasonCheckFailed:
		return "something it needs is missing"
	case host.ReasonEngineError:
		return "engine error"
	}
	return strings.ReplaceAll(string(reason), "_", " ")
}

// RunWords is how a run that failed, or whose end is not known, ended.
func RunWords(run host.JobRunRecord) string {
	switch {
	case run.State == host.JobRunUnknown:
		return "Outcome unknown"
	case run.Reason == host.ReasonOutOfMemory:
		return "Killed, out of memory"
	case run.ExitCode != nil && *run.ExitCode != 0 && (run.Reason == host.ReasonExited || run.Reason == ""):
		return fmt.Sprintf("Exited with %d", *run.ExitCode)
	}
	return Sentence(cmp.Or(ReasonWords(run.Reason), "failed"))
}

// HeldByRemovalNote is what to do about a decline that hostdeploy.HeldByRemoval
// names. The host's own words are shown with it and say which command is left.
const HeldByRemovalNote = "Nothing was changed: the remove command of an earlier deploy may still be running, and data is not saved or restored beside it. See on the host that its dill-snapshot- container has ended, then try again; the host asks again each time. Updating the service without saving it is not held back."

// DaysTo is how many days at is after now, by the days of its own time zone.
func DaysTo(at, now time.Time) int {
	now = now.In(at.Location())
	day := func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC) }
	return int(day(at).Sub(day(now)) / (24 * time.Hour))
}

// PastTime is a time gone by, by the days of its own time zone, with its day
// where that is not today.
func PastTime(at, now time.Time) string {
	clock := at.Format("15:04")
	switch DaysTo(at, now) {
	case 0:
		return clock
	case -1:
		return "yesterday " + clock
	}
	return at.Format("2 Jan ") + clock
}
