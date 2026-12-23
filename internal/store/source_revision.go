package store

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/umayr/brine/internal/snapshothistory"
)

var (
	ErrSourceUnavailable = errors.New("source revisions unavailable for this workspace")
	ErrSourceInterrupted = errors.New("source publication interrupted: preserve both directories and reconcile offline before further changes")
	ErrSourceStale       = errors.New("source changed since review; nothing restored")
	ErrSourceUncertain   = errors.New("source revision outcome unknown; inspect the current source and history, do not repeat this write")
)

// An ID is opaque, never an authorization. Only reachable revisions belong to
// this registration. Restores append; they cannot move the head backwards.
type SourceLineage struct {
	Identity  string   `json:"identity"`
	Revisions []string `json:"revisions"`
}

func hexID(id string) bool {
	if len(id) != 64 || id != strings.ToLower(id) {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}
func (l *SourceLineage) valid() bool {
	if l == nil {
		return true
	}
	if !hexID(l.Identity) || len(l.Revisions) == 0 || len(l.Revisions) > snapshothistory.MaxSourceArchiveObjects {
		return false
	}
	seen := map[string]bool{}
	for _, id := range l.Revisions {
		if !hexID(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

type SourceView struct {
	Scope, Baseline, Entrypoint string
	Revisions                   []string
	Files                       map[string][]byte
	// Ignored names plain files in the stack's folder that are not part of its
	// source, such as one a container wrote there. Capture leaves them out; a
	// restore, which replaces the folder, refuses while any are there.
	Ignored []string
}

// IgnoredFilesMessage says why a restore waits for files that are in the stack's
// folder and are not part of its source.
func IgnoredFilesMessage(names []string) string {
	return strings.Join(names, ", ") + " in the stack's folder are not part of its source, and a restore would leave them behind; move them out of the stack's folder on the host first. Nothing was restored."
}

type SourceUpdate struct {
	NewRevisions      []string
	SetAutoCheckpoint bool
	AutoCheckpoint    *bool // When SetAutoCheckpoint is true, nil means inherit.
	Entrypoint        string
	Files             map[string][]byte
	// By becomes Stack.SourceBy when Files rewrite the source.
	By string
} // nil Files: retain only, do not rewrite source.
type SourceChange func(SourceView) (SourceUpdate, error)
type RevisionWorkspace interface {
	ReviewSource(context.Context, string) (SourceView, error)
	CommitSource(context.Context, string, string, SourceChange) error
	CommitAutomaticCheckpoint(context.Context, string, string, SourceChange) error
	SourceCheckpointDefault() (bool, error)
	SetSourceCheckpointDefault(context.Context, bool) error
}

var ErrSourceCheckpointDisabled = errors.New("automatic source checkpoint disabled")

// A source save can succeed independently of its automatic checkpoint.
type SourceCheckpointStatus string

const (
	CheckpointNotRetained  SourceCheckpointStatus = "not-retained"
	CheckpointUnconfirmed  SourceCheckpointStatus = "unknown"
	SourceCheckpointHeader                        = "X-Brine-Source-Checkpoint"
)
