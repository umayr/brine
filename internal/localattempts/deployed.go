package localattempts

import "time"

// DeployedState is Brine's derived claim about which source revision a local
// stack was last deployed from. It is built only from this ledger.
type DeployedState string

const (
	// DeployedRevision: the newest conclusive lifecycle record is a deploy that
	// Dill returned without an error, for a known retained revision.
	DeployedRevision DeployedState = "deployed"
	// DeployedUnknown: a newer deploy, down or teardown has no recorded outcome,
	// or the last successful deploy cannot be tied to a retained revision.
	DeployedUnknown DeployedState = "unknown"
	// DeployedNever: no deploy has returned without an error for this stack.
	DeployedNever DeployedState = "never"
	// DeployedRemoved: the newest conclusive record is a down or teardown.
	DeployedRemoved DeployedState = "removed"
)

type Deployed struct {
	State DeployedState
	// Revision is the opaque retained revision ID when State is DeployedRevision.
	Revision string
	// Reason explains DeployedUnknown.
	Reason string
	// At is when the deciding record finished (or started, when it never finished).
	At time.Time
	// InProgress: a deploy, down or teardown newer than the deciding record is
	// still pending within the timeout. The deciding record is then history, not
	// the current state.
	InProgress       bool
	InProgressAction string
	InProgressAt     time.Time
	// LastFailed: a newer deploy, down or teardown returned an error. The marker
	// is unchanged, but the failure must stay visible beside it.
	LastFailed   bool
	LastFailedAt time.Time
}

// DeriveDeployed walks records (newest first, as List returns them) and decides
// the deployed marker. Only a deploy that returned without an error can set a
// revision. A returned error keeps the earlier marker unless Dill reported partial effects. An unknown or stale
// pending deploy, down or teardown makes the marker unknown until a later
// success. A recent pending record is in progress and is skipped.
func DeriveDeployed(records []Record, now time.Time, pendingAfter time.Duration) Deployed {
	var flags Deployed
	done := func(d Deployed) Deployed {
		d.InProgress, d.InProgressAction, d.InProgressAt = flags.InProgress, flags.InProgressAction, flags.InProgressAt
		d.LastFailed, d.LastFailedAt = flags.LastFailed, flags.LastFailedAt
		return d
	}
	for _, r := range records {
		action := r.Input.Action
		if action != "deploy" && action != "down" && action != "teardown" {
			continue
		}
		at := r.StartedAt
		if !r.FinishedAt.IsZero() {
			at = r.FinishedAt
		}
		switch r.State {
		case ReturnedError:
			// Dill reported that the target changed (complete or partial effects)
			// although the operation did not succeed: the earlier marker no
			// longer describes it.
			if r.Operation != nil && r.Operation.Effects != "none" {
				return done(Deployed{State: DeployedUnknown, At: at, Reason: "The last " + action + " did not succeed but changed the target (effects " + r.Operation.Effects + "). Inspect the target."})
			}
			if action == "deploy" && !flags.LastFailed {
				flags.LastFailed, flags.LastFailedAt = true, at
			}
			continue
		case Pending:
			if now.Sub(r.StartedAt) <= pendingAfter {
				if !flags.InProgress {
					flags.InProgress, flags.InProgressAction, flags.InProgressAt = true, action, r.StartedAt
				}
				continue
			}
			return done(Deployed{State: DeployedUnknown, At: at, Reason: "A " + action + " started but no outcome was recorded. Inspect the target."})
		case Unknown:
			return done(Deployed{State: DeployedUnknown, At: at, Reason: "The last " + action + " has an unknown outcome. Inspect the target."})
		case ReturnedOK:
			if r.Operation != nil && (r.Operation.Outcome != "succeeded" || (r.Operation.Effects != "complete" && r.Operation.Effects != "none")) {
				return done(Deployed{State: DeployedUnknown, At: at, Reason: "The last " + action + " was not recorded as a clean success. Inspect the target."})
			}
			if action != "deploy" {
				return done(Deployed{State: DeployedRemoved, At: at})
			}
			if r.Input.SourceRevision == "" {
				return done(Deployed{State: DeployedUnknown, At: at, Reason: "The last deploy that returned without an error did not use a retained source revision. Checkpoint the source before deploying to track it."})
			}
			return done(Deployed{State: DeployedRevision, Revision: r.Input.SourceRevision, At: at})
		}
	}
	return done(Deployed{State: DeployedNever})
}
