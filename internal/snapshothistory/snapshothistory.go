// Package snapshothistory holds Brine's encrypted stack source archive and the
// private filesystem and encryption helpers it is built on. Opening or
// initializing it neither enables a route nor sends, approves, restores, or
// executes anything.
package snapshothistory

import (
	"crypto/sha256"
	"errors"
)

const (
	// DefaultMaxBytes and DefaultMaxOperations are deliberately finite opt-in
	// limits. They count sealed archive bytes, including archive metadata and
	// retained failed-write remnants, rather than source byte length.
	DefaultMaxBytes      int64 = 2 << 30
	DefaultMaxOperations       = 100
)

var (
	ErrUnavailable   = errors.New("snapshot history unavailable")
	ErrCapacity      = errors.New("snapshot history capacity exhausted")
	ErrExists        = errors.New("snapshot history object already exists")
	ErrIndeterminate = errors.New("snapshot history outcome indeterminate; inspect private state; do not retry")
)

// ObjectID is the opaque identity a sealed value is bound to.
type ObjectID [sha256.Size]byte

// Options names pre-provisioned local paths. ArchiveDir and the parent of
// KeyFile must already be separately operator-owned private directories.
// WorkspaceDir is required only to prove that the archive and key are outside
// the editable workspace; this package does not read it.
type Options struct {
	ArchiveDir    string
	KeyFile       string
	WorkspaceDir  string
	StoreID       [sha256.Size]byte
	MaxBytes      int64
	MaxOperations int
}
