package web

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

// deployCourse is how a request that was sent goes, or went.
//
// State is sending, running, checking, done, declined, cancelled, failed or
// unknown. Checking is a request whose host cannot be asked just now: its last
// known steps are here, the deploy goes on there, and the page asks again.
// Unknown is the host's own answer that it cannot tell what happened.
//
// Steps are in the order they ended, the present one last. Began is when the
// request was sent, for a clock that runs; Took is that clock where it stopped,
// or "" while it runs and when the end is not known.
//
// Reason is why it failed, in words, and "" when the host named no cause that
// has any; Cause is the host's code for it, and Failed the step. Wrote says that a container failed,
// so that its last output can be asked for: it is in hostRecordView.Output of an
// ended request that was opened by itself (/host/status), not of those in a list.
type deployCourse struct {
	State         string
	Steps         []deployStep
	Began         time.Time
	Took          string
	Reason, Cause string
	Failed        deployStep
	Wrote         bool
}

// deployStep is one step: Words say it as State has it, such as "Replacing web"
// and "Replaced web", and At is the course's clock when it ended, or "" when
// that is not known or yet to come. State is running, done, failed, cancelled or
// unknown, Kind is sent or one of host.StepKind, and Of the service it is
// about, or else the thing.
type deployStep struct {
	Kind, State, Words, At string
	Of                     string
	Start                  time.Time
}

// Mark is the ui/mark of the step's state.
func (s deployStep) Mark() string {
	switch s.State {
	case "done":
		return "ok"
	case "running":
		return "running"
	case "failed":
		return "wrong"
	case "cancelled":
		return "off"
	}
	return "unknown"
}

// Now is the present step, or nil once the request has ended.
func (c deployCourse) Now() *deployStep {
	if len(c.Steps) == 0 || c.State != "sending" && c.State != "running" && c.State != "checking" {
		return nil
	}
	return &c.Steps[len(c.Steps)-1]
}

// courseWords are a step as it runs, when done and when failed. One that has no
// words for failing is "… failed".
var courseWords = map[string][3]string{
	"sent":                      {"Sending", "Sent", "Never arrived"},
	string(host.StepChecking):   {"Checking", "Checked", "Checks failed"},
	string(host.StepPulling):    {"Pulling %s", "Pulled %s"},
	string(host.StepSaving):     {"Saving data of %s", "Saved data of %s"},
	string(host.StepRestoring):  {"Restoring data of %s", "Restored data of %s"},
	string(host.StepJob):        {"Running %s", "Ran %s"},
	string(host.StepCheck):      {"Running check %s", "Check %s passed", "Check %s failed"},
	string(host.StepReplacing):  {"Replacing %s", "Replaced %s"},
	string(host.StepStarting):   {"Starting %s", "Started %s"},
	string(host.StepRestarting): {"Restarting %s", "Restarted %s"},
	string(host.StepStopping):   {"Stopping %s", "Stopped %s"},
	string(host.StepRemoving):   {"Removing %s", "Removed %s"},
	string(host.StepWaiting):    {"Waiting for %s", "%s runs", "%s did not stay up"},
	string(host.StepHealth):     {"Waiting for %s", "%s healthy", "%s not healthy"},
	string(host.StepReturning):  {"Putting %s back", "Put %s back"},
}

func sayStep(kind, name, state string) string {
	words, known := courseWords[kind]
	if !known {
		words = [3]string{kind + " %s", kind + " %s"}
	}
	say := words[0]
	switch state {
	case string(host.StepDone):
		say = words[1]
	case string(host.StepFailed):
		say = cmp.Or(words[2], words[0]+" failed")
	case string(host.StepCancelled):
		say += ", cancelled"
	case string(host.StepUnknown):
		say += ", outcome unknown"
	}
	if kind == "sent" || kind == string(host.StepChecking) {
		return say
	}
	return sentence(fmt.Sprintf(say, name))
}

// stepName is the service a step is about, or else the thing.
func stepName(r *agentapi.DeployResource) string { return cmp.Or(r.GetService(), r.GetName()) }

// clock is a time that passed, as "0:09" or "1:02:03".
func clock(d time.Duration) string {
	s := int(max(d, 0) / time.Second)
	if s < 3600 {
		return fmt.Sprintf("%d:%02d", s/60, s%60)
	}
	return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
}

// Reported is whether the host told any step.
func (c deployCourse) Reported() bool { return len(c.Steps) > 1 }

// courseOf is the course of rec by the last answer Brine has of it.
func courseOf(rec *hostdeploy.Record) deployCourse {
	if rec.State == hostdeploy.StateReviewed {
		return deployCourse{}
	}
	c := deployCourse{State: string(rec.Outcome), Began: rec.Sent()}
	switch {
	case rec.Fenced:
		c.State = "declined"
	case rec.Outcome == "":
		c.State = "sending"
	case rec.Outcome == hostdeploy.OutcomeSucceeded:
		c.State = "done"
	}
	sent := deployStep{Kind: "sent", State: "done", Start: c.Began}
	switch {
	case rec.Fenced:
		sent.State = "failed"
	case c.State == "sending":
		sent.State = "running"
	default:
		sent.At = clock(0)
	}
	sent.Words = sayStep(sent.Kind, "", sent.State)
	c.Steps = []deployStep{sent}

	steps := hostdeploy.ResultOf(rec).GetSteps()
	// The host's clock can differ from Brine's: its first step is taken to have
	// begun when the request was sent, and only what passed since is the host's.
	var first, last time.Time
	for _, s := range steps {
		if at := s.GetStart().AsTime(); first.IsZero() || at.Before(first) {
			first = at
		}
	}
	for _, s := range steps {
		name := stepName(s.GetResource())
		step := deployStep{Kind: s.GetKind(), State: s.GetState(), Words: sayStep(s.GetKind(), name, s.GetState()), Of: name, Start: c.Began.Add(s.GetStart().AsTime().Sub(first))}
		if s.GetEnd() != nil {
			last = s.GetEnd().AsTime()
			step.At = clock(last.Sub(first))
		}
		c.Steps = append(c.Steps, step)
		c.Wrote = c.Wrote || hostdeploy.EndedBadly(s)
		if c.Cause == "" && s.GetState() == string(host.StepFailed) {
			c.Cause, c.Reason, c.Failed = s.GetCause(), failedWords(s, name), step
		}
	}
	if rec.Final() && !last.IsZero() && !slices.ContainsFunc(c.Steps, func(s deployStep) bool { return s.State == string(host.StepUnknown) }) {
		c.Took = clock(last.Sub(first))
	}
	return c
}

// failedWords is why a step failed, or "" when its cause says no more than that
// it did.
func failedWords(s *agentapi.DeployStep, name string) string {
	switch cause := host.Reason(s.GetCause()); {
	case s.GetKind() == string(host.StepCheck):
		return "Check " + name + " failed."
	case cause == host.ReasonOutOfMemory:
		return sentence(name) + " ran out of memory and was killed."
	case cause == host.ReasonExited && s.ExitCode == nil:
		return sentence(name) + " ended by itself."
	case cause == host.ReasonExited && s.GetExitCode() == 137:
		return sentence(name) + " was killed (exit code 137)."
	case cause == host.ReasonExited:
		return fmt.Sprintf("%s ended with exit code %d.", sentence(name), s.GetExitCode())
	case cause == host.ReasonUnhealthy:
		return "The health check of " + name + " failed."
	case cause == host.ReasonTimeout && s.GetKind() == string(host.StepHealth):
		return sentence(name) + " was not healthy in time."
	case cause == host.ReasonTimeout:
		return sentence(name) + " was not up in time."
	case cause == host.ReasonImageUnavailable:
		return "The image " + name + " could not be pulled."
	}
	return ""
}

// lose notes that the host cannot be asked: what it was doing may be over.
func (c *deployCourse) lose() {
	if now := c.Now(); now != nil {
		c.State = "checking"
		if now.State == string(host.StepRunning) {
			now.State = string(host.StepUnknown)
			now.Words += ", outcome unknown"
		}
	}
}
