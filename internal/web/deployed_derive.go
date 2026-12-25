package web

import (
	"encoding/json"
	"slices"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// attemptState is how a deploy record of the stack's host ended, in the terms
// what is deployed is decided by.
type attemptState int

const (
	attemptPending attemptState = iota // sent, no outcome yet
	attemptOK                          // Dill reported success
	attemptError                       // Dill reported failure or cancellation
	attemptUnknown                     // no outcome can be stated
)

// deployAttempt is one deploy, down or teardown of the stack on its host.
type deployAttempt struct {
	Action string // deploy, down, teardown or recover
	State  attemptState
	// Effects is what a request that did not succeed did to the engine, as Dill
	// reported it: none, partial, complete or unknown.
	Effects               string
	StartedAt, FinishedAt time.Time
	// Record is the deploy record the attempt was read from.
	Record *hostdeploy.Record
}

// deployedState is Brine's derived claim about what a stack's last deploy left,
// built only from its host's deploy records.
type deployedState string

const (
	// deployedAt: the newest conclusive record is a deploy that succeeded.
	deployedAt deployedState = "deployed"
	// deployedUnknown: a newer deploy, down or teardown has no outcome, or did
	// not succeed and changed the target.
	deployedUnknown deployedState = "unknown"
	// deployedNever: no deploy has succeeded for this stack.
	deployedNever deployedState = "never"
	// deployedRemoved: the newest conclusive record is a down or teardown.
	deployedRemoved deployedState = "removed"
)

type deployed struct {
	State deployedState
	// Reason explains deployedUnknown.
	Reason string
	// Unanswered: deployedUnknown because a newer deploy, down or teardown has
	// no final answer (stale or unknown), not because of what one reported.
	Unanswered bool
	// Last is the record of the deploy that succeeded and decided the state:
	// what the stack last ran.
	Last *hostdeploy.Record
	// Newest is the request ID of the stack's newest request on the host that
	// was sent, of any action and outcome.
	Newest string
	// Stopped is set when the newest such request after Last is a stop: Brine
	// stopped what it deployed, so its plan differing is no drift.
	Stopped bool
	// At is when the deciding record finished (or started, when it never finished).
	At time.Time
	// InProgress: a deploy, down or teardown newer than the deciding record is
	// still pending within the timeout. The deciding record is then history, not
	// the current state.
	InProgress       bool
	InProgressAction string
	InProgressAt     time.Time
	// LastFailed: a newer deploy, down or teardown failed. The marker is
	// unchanged, but the failure must stay visible beside it.
	LastFailed   bool
	LastFailedAt time.Time
}

// deriveDeployed walks attempts (newest first) and decides the deployed marker.
// Only a deploy that succeeded sets deployedAt. A failure keeps the earlier
// marker unless Dill reported that it changed the target. An unknown or stale
// pending deploy, down or teardown makes the marker unknown until a later
// success. A recent pending attempt is in progress and is skipped.
func deriveDeployed(attempts []deployAttempt, now time.Time, pendingAfter time.Duration) deployed {
	var flags deployed
	done := func(d deployed) deployed {
		d.InProgress, d.InProgressAction, d.InProgressAt = flags.InProgress, flags.InProgressAction, flags.InProgressAt
		d.LastFailed, d.LastFailedAt = flags.LastFailed, flags.LastFailedAt
		return d
	}
	for _, a := range attempts {
		action := a.Action
		if action != "deploy" && action != "down" && action != "teardown" && action != "recover" {
			continue
		}
		at := a.StartedAt
		if !a.FinishedAt.IsZero() {
			at = a.FinishedAt
		}
		switch a.State {
		case attemptError:
			// Dill reported that the target changed (complete or partial effects)
			// although the request did not succeed: the earlier marker no longer
			// describes it.
			if a.Effects != "none" {
				return done(deployed{State: deployedUnknown, At: at, Reason: "The last " + action + " did not succeed but changed the target (effects " + a.Effects + "). Inspect the target."})
			}
			if action == "deploy" && !flags.LastFailed {
				flags.LastFailed, flags.LastFailedAt = true, at
			}
			continue
		case attemptPending:
			if now.Sub(a.StartedAt) <= pendingAfter {
				if !flags.InProgress {
					flags.InProgress, flags.InProgressAction, flags.InProgressAt = true, action, a.StartedAt
				}
				continue
			}
			return done(deployed{State: deployedUnknown, Unanswered: true, At: at, Reason: "A " + action + " started but no outcome was recorded. Inspect the target."})
		case attemptUnknown:
			return done(deployed{State: deployedUnknown, Unanswered: true, At: at, Reason: "The last " + action + " has an unknown outcome. Inspect the target."})
		case attemptOK:
			if action != "deploy" {
				return done(deployed{State: deployedRemoved, At: at})
			}
			return done(deployed{State: deployedAt, At: at, Last: a.Record})
		}
	}
	return done(deployed{State: deployedNever})
}

func (h *Handler) pendingAfter() time.Duration {
	if h.deployTimeout > 0 {
		return h.deployTimeout + time.Minute
	}
	return 15 * time.Minute
}

// deployState decides the stack's deployed marker from the deploy records of
// host.
func (h *Handler) deployState(st *store.Stack, host string) (deployed, error) {
	mine, err := h.hostDeploy.Store.ListSince(st.Name, st.CreatedAt)
	if err != nil {
		return deployed{}, err
	}
	return deployStateOf(mine, host, h.pendingAfter()), nil
}

// deployStateOf is deployState over records already read.
func deployStateOf(mine []*hostdeploy.Record, host string, pendingAfter time.Duration) deployed {
	attempts := hostAttempts(mine, host)
	slices.SortStableFunc(attempts, func(a, b deployAttempt) int { return b.StartedAt.Compare(a.StartedAt) })
	d := deriveDeployed(attempts, time.Now().UTC(), pendingAfter)
	var newest *hostdeploy.Record
	for _, rec := range mine {
		// A job changes neither what is deployed nor whether it is stopped.
		if rec.Host != host || rec.State == hostdeploy.StateReviewed || rec.ActionName() == hostdeploy.ActionJob {
			continue
		}
		if newest == nil || sentAt(rec).After(sentAt(newest)) {
			newest = rec
		}
	}
	if newest != nil {
		d.Newest = newest.RequestID
		d.Stopped = d.Last != nil && newest != d.Last && newest.ActionName() == hostdeploy.ActionStop && sentAt(newest).After(sentAt(d.Last))
	}
	return d
}

// sentAt is when a request was sent, or made when that was not kept.
func sentAt(rec *hostdeploy.Record) time.Time {
	if rec.SentAt != nil {
		return *rec.SentAt
	}
	return rec.CreatedAt
}

// hostAttempts puts the deploy records for host in the terms deriveDeployed
// decides by. Only up, update, down, teardown, recover and their outcomes
// count. A request Dill declined or fenced changed nothing, and neither did an
// update whose previous containers it reports back.
func hostAttempts(recs []*hostdeploy.Record, host string) []deployAttempt {
	var out []deployAttempt
	for _, rec := range recs {
		action := ""
		switch rec.ActionName() {
		case hostdeploy.ActionUp, hostdeploy.ActionUpdate:
			action = "deploy"
		case hostdeploy.ActionDown:
			action = "down"
		case hostdeploy.ActionTeardown:
			action = "teardown" // a removal
		case hostdeploy.ActionRecover:
			action = "recover"
		}
		if action == "" || rec.Host != host || rec.State == hostdeploy.StateReviewed || rec.Fenced || rec.Outcome == hostdeploy.OutcomeDeclined {
			continue
		}
		a := deployAttempt{Action: action, StartedAt: rec.CreatedAt, Record: rec}
		if rec.SentAt != nil {
			a.StartedAt = *rec.SentAt
		}
		switch rec.Outcome {
		case "", hostdeploy.OutcomeRunning:
			a.State = attemptPending
		case hostdeploy.OutcomeSucceeded:
			a.State, a.FinishedAt = attemptOK, rec.UpdatedAt
		case hostdeploy.OutcomeFailed, hostdeploy.OutcomeCancelled:
			a.State, a.FinishedAt, a.Effects = attemptError, rec.UpdatedAt, resultEffects(rec.Result)
			if a.Effects == "unknown" {
				a.State = attemptUnknown
			}
		default: // unknown, acknowledged or not, and any word Dill adds later
			a.State, a.FinishedAt = attemptUnknown, rec.UpdatedAt
		}
		if rec.RollbackState() == hostdeploy.RolledBack {
			a.State, a.Effects = attemptError, "none"
		}
		out = append(out, a)
	}
	return settleRecovers(out)
}

// settleRecovers applies each recover that succeeded to what was before it, and
// leaves attempts without one as they are.
func settleRecovers(attempts []deployAttempt) []deployAttempt {
	succeeded := func(a deployAttempt) bool { return a.Action == "recover" && a.State == attemptOK }
	if !slices.ContainsFunc(attempts, succeeded) {
		return attempts
	}
	// Oldest first: a recover is about the request before it.
	slices.SortStableFunc(attempts, func(a, b deployAttempt) int { return a.StartedAt.Compare(b.StartedAt) })
	var out []deployAttempt
	for _, a := range attempts {
		if succeeded(a) {
			out = recovered(out, a)
		} else {
			out = append(out, a)
		}
	}
	return out
}

// recovered applies a recover that succeeded to the attempts before it, oldest
// first. It can say what runs only when the request just before it is Brine's
// own update with rollback that did not end cleanly, and that update created no
// container anew. Keeping the previous containers then leaves what was there
// before it. Keeping the current ones is that update only if every container it
// was to replace had been. Anything else leaves it unknown.
func recovered(before []deployAttempt, a deployAttempt) []deployAttempt {
	unknown := a
	unknown.State = attemptUnknown
	n := len(before) - 1
	if n < 0 {
		return append(before, unknown)
	}
	last := before[n]
	if last.Action != "deploy" || last.State == attemptOK || !last.Record.Rollback() || last.Record.RollbackState() == hostdeploy.RolledBack {
		return append(before, unknown)
	}
	update, err := hostdeploy.PlanOf(last.Record)
	if err != nil {
		return append(before, unknown)
	}
	recovery, err := hostdeploy.PlanOf(a.Record)
	if err != nil {
		return append(before, unknown)
	}
	kept := map[string]bool{}
	for _, c := range recovery.GetChanges() {
		if c.GetVerb() == "keep" {
			kept[c.GetResource().GetService()] = true
		}
	}
	whole := true
	for _, c := range update.GetChanges() {
		if c.GetResource().GetKind() != "container" {
			continue
		}
		switch c.GetVerb() {
		case "create":
			return append(before, unknown)
		case "recreate":
			whole = whole && kept[c.GetResource().GetService()]
		}
	}
	switch a.Record.Recover() {
	case hostdeploy.RecoverPrevious:
		return before[:n]
	case hostdeploy.RecoverCurrent:
		if whole {
			before[n].State, before[n].FinishedAt = attemptOK, a.FinishedAt
			return before
		}
	}
	return append(before, unknown)
}

// resultEffects reads what a request that did not succeed did to the engine
// from Dill's per-resource states. Only not_attempted, kept, skipped and
// not_needed mean a resource was left alone: a failed one may have changed the engine before it failed (a
// recreate that removed the old container), so it counts as done. Unknown, a
// state Dill adds later and an unreadable result are unknown.
func resultEffects(raw json.RawMessage) string {
	var res agentapi.DeployResult
	if len(raw) == 0 || protojson.Unmarshal(raw, &res) != nil {
		return "unknown"
	}
	effects := "none"
	for _, r := range res.GetResources() {
		switch r.GetState() {
		case "not_attempted", "kept", "skipped", "not_needed":
		case "done", "failed":
			effects = "partial"
		default:
			return "unknown"
		}
	}
	return effects
}
