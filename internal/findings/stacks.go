package findings

import (
	"cmp"
	"strings"
	"time"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/moves"
	"github.com/umayr/brine/internal/store"
)

// WaitingPlan is a plan of the stack at Stack that waits for a second person.
type WaitingPlan struct {
	Stack, PlannedBy string
	// Automatic is set for a plan no person made.
	Automatic bool
	At        time.Time
	Expired   bool
}

// Move is what is known of the move of the stack at Stack to another host: its
// last move, or why that cannot be read.
type Move struct {
	Stack string
	View  *moves.View
	Err   error
}

// AutoReason is why a Git auto-deploy pass did not deploy, in words, or as it
// was given.
func AutoReason(s deploys.AutoDeployStatus) string {
	if s.Reason == "" {
		return ""
	}
	return cmp.Or(RefusalSentences[s.Reason], strings.TrimSuffix(Sentence(strings.ReplaceAll(s.Reason, "_", " ")), ".")+".")
}

// autoKinds are the states of an auto-deploy that need a person.
var autoKinds = map[string]Kind{"failed": AutoDeployFailed, "refused": AutoDeployRefused, "unknown": AutoDeployUnknown}

// stackFindings is what is wrong with a stack's source, its last checks, its
// moves and its waiting plans.
func (j *judging) stackFindings() []Finding {
	var out []Finding
	for _, s := range j.Stacks {
		if s.Git == nil || s.Git.SyncError == "" {
			continue
		}
		f := Finding{Kind: GitSyncFailed, Severity: Warn, Word: "Git sync failed", Reason: store.RedactURLs(s.Git.SyncError), Subject: of(j.at(s.Host, s.Name))}
		if s.Git.LastSyncAt != nil && !s.Git.LastSyncAt.IsZero() {
			f.Since, f.SinceIs = *s.Git.LastSyncAt, LastSync
		}
		out = append(out, f)
	}
	for _, at := range j.Changed {
		out = append(out, Finding{Kind: ChangedOutside, Severity: Err, Word: "changed outside Brine",
			Reason: "The last check found containers that differ from what Brine deployed.", Subject: of(at)})
	}
	for _, s := range j.Stacks {
		at := j.at(s.Host, s.Name)
		status, ok := j.AutoDeploys[at]
		// A sync that failed is why, and has its own finding.
		if !ok || autoKinds[status.State] == "" || s.Git != nil && s.Git.SyncError != "" {
			continue
		}
		sev := Err
		if status.State == "unknown" {
			sev = Unknown
		}
		out = append(out, Finding{Kind: autoKinds[status.State], Severity: sev, Word: "auto-deploy " + status.State, Reason: AutoReason(status),
			Subject: of(at), Since: status.At, SinceIs: since(status.At, Happened), Occurrence: once(status.Commit)})
	}
	for _, m := range j.Moves {
		if f, ok := moveFinding(m); ok {
			f.Since, f.SinceIs = j.now, Judged
			if m.View != nil {
				f.Occurrence = once(m.View.ID)
			}
			out = append(out, f)
		}
	}
	for _, a := range j.Asking {
		out = append(out, Finding{Kind: RoutineWaiting, Severity: Warn, Word: "Routine waits for you",
			Reason: a.Name + " stopped here. Try again, skip or stop.", Subject: of(a.Stack), Routine: a.Routine,
			Since: a.Since, SinceIs: since(a.Since, Happened), Occurrence: once(a.Question)})
	}
	for _, w := range j.Waiting {
		// A person's expired plan is left to its stack's page; an automatic one
		// stays, as nothing else would say that its commit was never deployed.
		if w.Expired && !w.Automatic {
			continue
		}
		f := Finding{Kind: ApprovalWaiting, Severity: Warn, Word: "Waiting for approval", Reason: "Planned by " + w.PlannedBy + ". Another person has to approve it.",
			Subject: of(w.Stack), Since: w.At, SinceIs: Planned, Occurrence: once(w.At.UTC().Format(time.RFC3339Nano))}
		if w.Expired {
			f.Kind, f.Word, f.Reason = ApprovalExpired, "Approval expired", "The automatic deploy was not approved in 7 days, so this commit is not deployed. Plan again."
		}
		out = append(out, f)
	}
	return out
}

// since is when, for a time that was reported.
func since(at time.Time, when When) When {
	if at.IsZero() {
		return ""
	}
	return when
}

// Asking is a run of a routine that waits for a person.
type Asking struct {
	// Stack is the "host/name" of the stack whose item did not succeed.
	Stack         string
	Routine, Name string
	// Question tells this question of the routine's runs from every other.
	Question string
	Since    time.Time
}

// moveFinding is the finding of a stack that is being moved.
func moveFinding(m Move) (Finding, bool) {
	out := Finding{Subject: of(m.Stack)}
	switch v := m.View; {
	case m.Err != nil:
		out.Kind, out.Severity, out.Word, out.Reason = MoveUnknown, Unknown, "Move outcome unknown", Sentence(m.Err.Error())+"."
	case v != nil && v.Waits():
		out.Kind, out.Severity, out.Word, out.Reason = MoveWaiting, Err, "Move waits for you", Sentence(v.Why.Error())+"."
	case v != nil && v.Active():
		out.Kind, out.Severity, out.Word, out.Reason = MoveRunning, Warn, "Moving to another host", "To "+v.To.Name+". Nothing else is done with it until that has ended."
	default:
		return out, false
	}
	return out, true
}
