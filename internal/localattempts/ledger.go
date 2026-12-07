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

const maxRecords = 512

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
	Stack           string    `json:"stack"`
	Actor           string    `json:"actor"`
	Source          string    `json:"source"`
	Action          string    `json:"action"`
	TargetDigest    string    `json:"target_digest"`
	InputsTag       string    `json:"inputs_tag"`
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
