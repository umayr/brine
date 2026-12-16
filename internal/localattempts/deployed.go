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
}

// DeriveDeployed walks records (newest first, as List returns them) and decides
// the deployed marker. Only a deploy that returned without an error can set a
// revision. A returned error keeps the earlier marker. An unknown or stale
// pending deploy, down or teardown makes the marker unknown until a later
// success. A recent pending record is in progress and is skipped.
func DeriveDeployed(records []Record, now time.Time, pendingAfter time.Duration) Deployed {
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
			continue
		case Pending:
			if now.Sub(r.StartedAt) <= pendingAfter {
				continue
			}
			return Deployed{State: DeployedUnknown, At: at, Reason: "A " + action + " started but no outcome was recorded. Inspect the target."}
		case Unknown:
			return Deployed{State: DeployedUnknown, At: at, Reason: "The last " + action + " has an unknown outcome. Inspect the target."}
		case ReturnedOK:
			if action != "deploy" {
				return Deployed{State: DeployedRemoved, At: at}
			}
			if r.Input.SourceRevision == "" {
				return Deployed{State: DeployedUnknown, At: at, Reason: "The last deploy that returned without an error did not use a retained source revision. Checkpoint the source before deploying to track it."}
			}
			return Deployed{State: DeployedRevision, Revision: r.Input.SourceRevision, At: at}
		}
	}
	return Deployed{State: DeployedNever}
}
