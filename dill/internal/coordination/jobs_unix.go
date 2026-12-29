//go:build linux || darwin

package coordination

import (
	"context"
	"errors"
	"os"

	"golang.org/x/sys/unix"

	"github.com/umayr/brine/dill/internal/stacklock"
)

// The runs of one stack's jobs on one engine are one file, replaced whole, and
// what each run wrote is a file of its own. A run ends while nobody holds the
// stack's lock, so whoever changes them holds that of LockJobs.

const (
	maxJobRecords = 16 << 20
	// MaxJobLog bounds what is kept of a run's output.
	MaxJobLog = 256 << 10
)

func (s *State) jobsName(engine, stack string) string {
	return "jobs-" + nameFor(s.headKey(engine, stack))
}

func (s *State) jobLogName(engine, stack, run string) string {
	return "joblog-" + nameFor(s.lockKey("job-log:"+engine+"\x00"+stack, run))
}

// LockJobs waits for the lock of the stack's job records. It is held only while
// they are read and written, and taken after the stack's where both are.
func (s *State) LockJobs(ctx context.Context, engine, stack string) (*stacklock.Lock, error) {
	ctx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	return stacklock.AcquireAt(ctx, s.dir, s.lockKey("jobs:"+engine, stack))
}

// ReadJobs returns the file, or nil when there is none.
func (s *State) ReadJobs(engine, stack string) ([]byte, error) {
	return s.readOptional(s.jobsName(engine, stack), maxJobRecords)
}

// WriteJobs replaces the file.
func (s *State) WriteJobs(engine, stack string, data []byte) error {
	if len(data) > maxJobRecords || s.replace(s.jobsName(engine, stack), data) != nil {
		return ErrRequestState
	}
	return nil
}

// ReadJobLog returns what is kept of a run's output, or nil when nothing is.
func (s *State) ReadJobLog(engine, stack, run string) ([]byte, error) {
	return s.readOptional(s.jobLogName(engine, stack, run), MaxJobLog)
}

// WriteJobLog replaces it.
func (s *State) WriteJobLog(engine, stack, run string, data []byte) error {
	if len(data) > MaxJobLog || s.replace(s.jobLogName(engine, stack, run), data) != nil {
		return ErrRequestState
	}
	return nil
}

// RemoveJobLog removes it. None is no error.
func (s *State) RemoveJobLog(engine, stack, run string) error {
	err := unix.Unlinkat(int(s.dir.Fd()), s.jobLogName(engine, stack, run), 0)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return ErrRequestState
	}
	return nil
}

func (s *State) readOptional(name string, limit int64) ([]byte, error) {
	data, err := s.readFile(name, limit)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, ErrRequestState
	}
	return data, nil
}
