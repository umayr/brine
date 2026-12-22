//go:build linux || darwin

package coordination

import (
	"errors"

	"github.com/umayr/brine/dill/internal/stacklock"
)

// LockSecrets takes the lock on a stack's secret files without waiting. Writing
// and removing them holds it, as does anything that must not see them change.
// It names no engine: the files are the same whichever engine mounts them.
func (s *State) LockSecrets(stack string) (release func(), err error) {
	lock, err := stacklock.TryAcquireAt(s.dir, s.lockKey("secret-stack", stack))
	if errors.Is(err, stacklock.ErrBusy) {
		return nil, ErrStackBusy
	}
	if err != nil {
		return nil, ErrRequestState
	}
	return func() { lock.Release() }, nil
}
