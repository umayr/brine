//go:build linux || darwin

package coordination

import (
	"errors"
	"os"
)

// The snapshot records of one stack on one engine are one file beside the
// journal, replaced whole. Whoever writes it holds the stack's lock.

const maxSnapshotRecords = 4 << 20

func (s *State) snapshotsName(engine, stack string) string {
	return "snapshots-" + nameFor(s.headKey(engine, stack))
}

// ReadSnapshots returns the file, or nil when there is none.
func (s *State) ReadSnapshots(engine, stack string) ([]byte, error) {
	data, err := s.readFile(s.snapshotsName(engine, stack), maxSnapshotRecords)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, ErrRequestState
	}
	return data, nil
}

// WriteSnapshots replaces the file.
func (s *State) WriteSnapshots(engine, stack string, data []byte) error {
	if len(data) > maxSnapshotRecords || s.replace(s.snapshotsName(engine, stack), data) != nil {
		return ErrRequestState
	}
	return nil
}
