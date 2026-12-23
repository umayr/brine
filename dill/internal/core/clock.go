package core

import (
	"time"

	"github.com/umayr/brine/dill/internal/config"
)

// DefaultRestoreTimeout bounds a restore whose snapshot block sets no timeout.
// A restore is not bounded by the deployment's: cut short, it leaves the data
// unknown.
const DefaultRestoreTimeout = 6 * time.Hour

// RestoreTimeout is the longest the restore command of a service may run.
func RestoreTimeout(spec *config.Snapshot) time.Duration {
	if spec.Timeout == nil {
		return DefaultRestoreTimeout
	}
	return time.Duration(*spec.Timeout) * time.Second
}

// restoreBound is the longest a whole restore takes: the safety copy, the
// command, and stopping what uses the data.
func restoreBound(spec *config.Snapshot) time.Duration {
	return 2*RestoreTimeout(spec) + 10*time.Minute
}
