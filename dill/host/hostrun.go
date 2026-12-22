package host

import "github.com/umayr/brine/dill/internal/core"

// The runner of the host commands that snapshot blocks name. See
// [core.SnapshotRunner].
type (
	SnapshotRunner    = core.SnapshotRunner
	HostRun           = core.HostRun
	HostRunState      = core.HostRunState
	SnapshotOperation = core.SnapshotOperation
)

// The states of a host command, and what one is run for.
const (
	HostSucceeded  = core.HostSucceeded
	HostFailed     = core.HostFailed
	HostStopped    = core.HostStopped
	HostUnknown    = core.HostUnknown
	HostRunning    = core.HostRunning
	HostNotStarted = core.HostNotStarted

	SnapshotOperationSave    = core.SnapshotOperationSave
	SnapshotOperationRestore = core.SnapshotOperationRestore
	SnapshotOperationRemove  = core.SnapshotOperationRemove
)
