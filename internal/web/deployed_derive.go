package web

import (
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
)

// attemptState is how a deploy record of the stack's host ended, in the terms
// the deployed revision is decided by.
type attemptState int

const (
	attemptPending attemptState = iota // sent, no outcome yet
	attemptOK                          // Dill reported success
	attemptError                       // Dill reported failure or cancellation
	attemptUnknown                     // no outcome can be stated
)

// deployAttempt is one deploy, down or teardown of the stack on its host.
type deployAttempt struct {
	Action   string // deploy, down, teardown or recover
	Revision string // the retained revision a workspace deploy read its files from
	State    attemptState
	// Effects is what a request that did not succeed did to the engine, as Dill
	// reported it: none, partial, complete or unknown.
	Effects               string
	StartedAt, FinishedAt time.Time
	// Record is the deploy record the attempt was read from.
	Record *hostdeploy.Record
}

// deployedState is Brine's derived claim about which source revision a stack
// was last deployed from, built only from its host's deploy records.
type deployedState string

const (
	// deployedAt: the newest conclusive record is a deploy that succeeded, for a
	// known retained revision.
	deployedAt deployedState = "deployed"
	// deployedUnknown: a newer deploy, down or teardown has no outcome, or the
	// last successful deploy cannot be tied to a retained revision.
	deployedUnknown deployedState = "unknown"
	// deployedNever: no deploy has succeeded for this stack.
	deployedNever deployedState = "never"
	// deployedRemoved: the newest conclusive record is a down or teardown.
	deployedRemoved deployedState = "removed"
)

type deployed struct {
	State deployedState
	// Revision is the opaque retained revision ID when State is deployedAt.
	Revision string
	// Reason explains deployedUnknown.
	Reason string
	// Unanswered: deployedUnknown because a newer deploy, down or teardown has
	// no final answer (stale or unknown), not because of what one reported.
	Unanswered bool
	// Last is the record of the deploy that succeeded and decided the marker,
	// with or without a retained revision: what the stack last ran.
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
// Only a deploy that succeeded can set a revision. A failure keeps the earlier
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
			if a.Revision == "" {
				return done(deployed{State: deployedUnknown, At: at, Last: a.Record, Reason: "The last deploy that succeeded did not use a retained source revision. Checkpoint the source before deploying to track it."})
			}
			return done(deployed{State: deployedAt, Revision: a.Revision, At: at, Last: a.Record})
		}
	}
	return done(deployed{State: deployedNever})
}
