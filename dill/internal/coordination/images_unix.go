//go:build linux || darwin

package coordination

import (
	"context"
	"errors"
	"strings"

	"github.com/umayr/brine/dill/internal/stacklock"
)

// Images are removed by hand only while nothing that may need them runs: every
// operation that changes a stack shares one lock of the state folder, and a
// removal holds it alone.

func (s *State) imagesKey() [32]byte { return s.lockKey("images", "all") }

// ShareImages keeps images from being removed until the caller releases it,
// waiting for a removal that holds them. ctx needs a deadline or the wait is
// bounded by requestWait.
func (s *State) ShareImages(ctx context.Context) (release func(), err error) {
	ctx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	lock, err := stacklock.AcquireSharedAt(ctx, s.dir, s.imagesKey())
	if err != nil {
		return nil, ErrRequestState
	}
	return func() { lock.Release() }, nil
}

// HoldImages is the lock of a removal. It does not wait: ErrStackBusy means an
// operation or another removal is running.
func (s *State) HoldImages() (release func(), err error) {
	lock, err := stacklock.TryAcquireAt(s.dir, s.imagesKey())
	if errors.Is(err, stacklock.ErrBusy) {
		return nil, ErrStackBusy
	}
	if err != nil {
		return nil, ErrRequestState
	}
	return func() { lock.Release() }, nil
}

// AllSnapshots is the snapshot records of every stack on every engine.
func (s *State) AllSnapshots() ([][]byte, error) {
	names, err := s.names()
	if err != nil {
		return nil, ErrRequestState
	}
	var out [][]byte
	for _, name := range names {
		rest, ours := strings.CutPrefix(name, "snapshots-")
		if !ours || !strings.HasSuffix(rest, ".json") {
			continue
		}
		data, err := s.readFile(name, maxSnapshotRecords)
		if err != nil {
			return nil, ErrRequestState
		}
		out = append(out, data)
	}
	return out, nil
}
