//go:build linux || darwin

package coordination

import (
	"errors"
	"os"

	"github.com/umayr/brine/dill/internal/stacklock"
)

// The record of the last move of one stack on one engine is one file, replaced
// whole. Whoever writes it holds the stack's lock or that of LockMove.

const maxMoveRecord = 4 << 20

func (s *State) moveName(engine, stack string) string {
	return "move-" + nameFor(s.headKey(engine, stack))
}

// ReadMove returns the file, or nil when there is none.
func (s *State) ReadMove(engine, stack string) ([]byte, error) {
	data, err := s.readFile(s.moveName(engine, stack), maxMoveRecord)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, ErrRequestState
	}
	return data, nil
}

// WriteMove replaces the file.
func (s *State) WriteMove(engine, stack string, data []byte) error {
	if len(data) > maxMoveRecord || s.replace(s.moveName(engine, stack), data) != nil {
		return ErrRequestState
	}
	return nil
}

// LockMove takes the lock of whoever reads or writes the stack's data for a
// move, or returns [ErrStackBusy] at once. It ends with the process.
func (s *State) LockMove(engine, stack string) (*stacklock.Lock, error) {
	lock, err := stacklock.TryAcquireAt(s.dir, s.moveLockKey(engine, stack))
	if errors.Is(err, stacklock.ErrBusy) {
		return nil, ErrStackBusy
	}
	return lock, err
}

// LockedMove reports whether [State.LockMove] was ever called for the stack.
func (s *State) LockedMove(engine, stack string) bool {
	return stacklock.ExistsAt(s.dir, s.moveLockKey(engine, stack))
}

func (s *State) moveLockKey(engine, stack string) [32]byte {
	return s.lockKey("move-copy:"+engine, stack)
}
