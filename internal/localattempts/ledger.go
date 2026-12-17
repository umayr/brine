// Package localattempts stores Brine's observations of ordinary local launches.
// The data is not engine health, a Dill receipt, or permission to retry.
package localattempts

import (
	"errors"
	"time"
)

var (
	ErrUnavailable = errors.New("local attempt history unavailable")
	ErrCapacity    = errors.New("local attempt history capacity reached")
)

type State string

const (
	// Pending means Brine reached its launch boundary. After interruption, the
	// target effects remain unknown. It does not mean Dill admitted the operation.
	Pending       State = "pending"
	ReturnedOK    State = "returned_ok"
	ReturnedError State = "returned_error"
	Unknown       State = "unknown"
)

// Input intentionally carries no source, plan body, command output or credential.
// TargetDigest identifies the configured endpoint, not the daemon's identity.
// InputsTag is optional, non-executable evidence about Brine-managed inputs.
type Input struct {
	Stack        string `json:"stack"`
	Actor        string `json:"actor"`
	Source       string `json:"source"`
	Action       string `json:"action"`
	TargetDigest string `json:"target_digest"`
	InputsTag    string `json:"inputs_tag"`
	// SourceRevision is the retained source revision (opaque 64-hex ID) that
	// matched the workspace files when a deploy launched. Empty means the files
	// were not a retained revision, or retention could not be read.
	SourceRevision  string    `json:"source_revision,omitempty"`
	RegisteredAt    time.Time `json:"registered_at"`
	SourceUpdatedAt time.Time `json:"source_updated_at"`
}

// Operation is what Dill's dill.operation/1 result reported for the attempt.
// Outcome and Effects are independent and kept verbatim. An empty ID with
// outcome and effects "unknown" means Dill returned no valid terminal result.
type Operation struct {
	ID      string `json:"id,omitempty"`
	Outcome string `json:"outcome"`
	Effects string `json:"effects"`
}

type Record struct {
	ID         string    `json:"id"`
	Input      Input     `json:"input"`
	State      State     `json:"state"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	// Operation is optional: absent on attempts that predate operation results
	// and on legacy-path actions. Older Brine refuses a ledger that holds it.
	Operation *Operation `json:"operation,omitempty"`
}

// MaxRecords is the most records the ledger keeps; at capacity it stops recording.
const MaxRecords = 512

// Lister loads the whole ledger with one read.
type Lister interface {
	ListAll() ([]Record, error)
}

// Reader is the read side the UI needs. Only the Linux Store implements it.
type Reader interface {
	List(stack string, registeredAt time.Time) ([]Record, error)
}

// Summary is Dill's reported outcome and effects in words, for the operator.
// Effects are reported independently of the outcome and never inferred from it.
//
// state is the recorded attempt state. An Unknown attempt whose reported outcome
// and effects are both known was contradicted by the exit status or a fixed
// error, and the text says so instead of repeating the contradicted claim.
func (o *Operation) Summary(state State) string {
	if o == nil {
		return ""
	}
	if state == Unknown && o.Outcome != "unknown" && o.Effects != "unknown" {
		return "Dill reported " + o.Outcome + " (effects " + o.Effects + "), but the exit status or a reported error contradicts it; the outcome is unknown."
	}
	var effects string
	switch o.Effects {
	case "none":
		effects = "no change to the target was attempted"
	case "complete":
		effects = "every attempted change was acknowledged"
	case "partial":
		effects = "some changes were applied before it stopped; nothing was rolled back"
	default:
		effects = "the effects on the target are unknown"
	}
	if o.ID == "" && o.Outcome == "unknown" {
		return "Dill returned no valid result: the outcome is unknown and " + effects + "."
	}
	return "Dill reported " + o.Outcome + ": " + effects + "."
}
