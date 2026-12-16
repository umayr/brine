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

type Record struct {
	ID         string    `json:"id"`
	Input      Input     `json:"input"`
	State      State     `json:"state"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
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
