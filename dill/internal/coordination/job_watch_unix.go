//go:build linux || darwin

package coordination

import (
	"context"
	"errors"
	"strings"

	"github.com/umayr/brine/dill/internal/stacklock"
)

// A watcher brings the runs of one engine's jobs to their end, without holding
// any stack's lock but to start one.

// TryLockJobWatch takes the lock of the engine's one watcher, held as long as it
// runs, or returns ErrStackBusy.
func (s *State) TryLockJobWatch(engine string) (*stacklock.Lock, error) {
	lock, err := stacklock.TryAcquireAt(s.dir, s.lockKey("job-watch", engine))
	if errors.Is(err, stacklock.ErrBusy) {
		return nil, ErrStackBusy
	}
	if err != nil {
		return nil, ErrRequestState
	}
	return lock, nil
}

// TryLockStack takes the stack's lock without waiting, as a request does, for a
// change that no request makes. A stack that is blocked is a [*BlockedError].
func (s *State) TryLockStack(ctx context.Context, engine, stack string) (*stacklock.Lock, error) {
	lock, err := s.TryHoldStack(engine, stack)
	if err != nil {
		return nil, err
	}
	if err := s.checkBlocked(ctx, engine, stack); err != nil {
		lock.Release()
		return nil, err
	}
	return lock, nil
}

// TryHoldStack takes it, blocked or not: whoever holds it knows that nothing
// else is changing the stack.
func (s *State) TryHoldStack(engine, stack string) (*stacklock.Lock, error) {
	lock, err := stacklock.TryAcquireAt(s.dir, s.headKey(engine, stack))
	if errors.Is(err, stacklock.ErrBusy) {
		return nil, ErrStackBusy
	}
	if err != nil {
		return nil, ErrRequestState
	}
	return lock, nil
}

// JobFiles names the job records of every stack and engine.
func (s *State) JobFiles() ([]string, error) {
	all, err := s.names()
	if err != nil {
		return nil, ErrRequestState
	}
	var out []string
	for _, name := range all {
		if strings.HasPrefix(name, "jobs-") && strings.HasSuffix(name, ".json") {
			out = append(out, name)
		}
	}
	return out, nil
}

// ReadJobFile returns one that [State.JobFiles] named, or nil when it is gone.
func (s *State) ReadJobFile(name string) ([]byte, error) {
	return s.readOptional(name, maxJobRecords)
}
