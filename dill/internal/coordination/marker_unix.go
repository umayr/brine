//go:build linux || darwin

package coordination

import (
	"context"
	"errors"

	"github.com/umayr/brine/dill/internal/stacklock"
)

// MarkerToken proves which folder a state marker names. It is derived from the
// folder's identity key, which never leaves the folder, so only a process that
// opened this very folder can compute it.
func (s *State) MarkerToken() string { return s.token("state-marker", "dill.state-marker/1") }

// WaitStack takes the lock a host Apply holds on a stack for its whole run (see
// [PendingRequest.Lock]), waiting until ctx ends. busy is called once if the
// lock is held when WaitStack starts. ctx must have a deadline. The caller
// releases the lock it returns.
func (s *State) WaitStack(ctx context.Context, engine, stack string, busy func()) (*stacklock.Lock, error) {
	if engine == "" || stack == "" {
		return nil, ErrRequestInvalid
	}
	key := s.headKey(engine, stack)
	lock, err := stacklock.TryAcquireAt(s.dir, key)
	if !errors.Is(err, stacklock.ErrBusy) {
		return lock, err
	}
	if busy != nil {
		busy()
	}
	return stacklock.AcquireAt(ctx, s.dir, key)
}

// Unresolved names the request whose unknown outcome blocks host Applies of the
// stack until someone acknowledges it, or returns "". Call it holding the lock
// WaitStack returned.
func (s *State) Unresolved(ctx context.Context, engine, stack string) (string, error) {
	err := s.checkBlocked(ctx, engine, stack)
	if blocked, ok := errors.AsType[*BlockedError](err); ok {
		return blocked.RequestID, nil
	}
	return "", err
}
