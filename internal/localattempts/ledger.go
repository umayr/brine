// Package localattempts decides a stack's deployed revision from its deploy
// records, put in the terms below. The data is not engine health, a Dill
// receipt, or permission to retry.
package localattempts

import "time"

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
