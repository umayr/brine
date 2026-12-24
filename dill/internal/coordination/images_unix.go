//go:build linux || darwin

package coordination

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/stacklock"
)

// Images are removed by hand only while nothing that may need them runs. Every
// operation that changes a stack holds the "wanted" lock, shared, from before it
// waits until it ends, and the "images" lock, shared, while it runs. A removal
// takes "images" alone, for one image, and only when nothing wants it: so it
// gives way to an operation that waits.

const (
	maxImageNote = 1 << 20
	// imageWait bounds a wait whose context has no deadline: longer than the
	// slowest removal of one image.
	imageWait = 10 * time.Minute
)

func (s *State) imagesKey() [32]byte { return s.lockKey("images", "all") }
func (s *State) wantedKey() [32]byte { return s.lockKey("images", "wanted") }

// ShareImages keeps images from being removed until the caller releases it. It
// waits, until ctx ends, for a removal of one image, and calls waiting once if
// it has to.
func (s *State) ShareImages(ctx context.Context, waiting func()) (release func(), err error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, imageWait)
		defer cancel()
	}
	wanted, err := stacklock.AcquireSharedAt(ctx, s.dir, s.wantedKey())
	if err != nil {
		return nil, ErrRequestState
	}
	images, err := stacklock.TryAcquireSharedAt(s.dir, s.imagesKey())
	if errors.Is(err, stacklock.ErrBusy) {
		if waiting != nil {
			waiting()
		}
		images, err = stacklock.AcquireSharedAt(ctx, s.dir, s.imagesKey())
	}
	if err != nil {
		wanted.Release()
		return nil, ErrRequestState
	}
	return func() { images.Release(); wanted.Release() }, nil
}

// HoldImages is the lock of the removal of one image. It does not wait:
// ErrStackBusy means an operation runs or waits, or another removal runs.
func (s *State) HoldImages() (release func(), err error) {
	busy := func(err error) error {
		if errors.Is(err, stacklock.ErrBusy) {
			return ErrStackBusy
		}
		return ErrRequestState
	}
	wanted, err := stacklock.TryAcquireAt(s.dir, s.wantedKey())
	if err != nil {
		return nil, busy(err)
	}
	// Let go at once, so that an operation arriving now can say it waits.
	wanted.Release()
	images, err := stacklock.TryAcquireAt(s.dir, s.imagesKey())
	if err != nil {
		return nil, busy(err)
	}
	return func() { images.Release() }, nil
}

// ImageNote is the images the recipes of a stack name: those of the last up
// that succeeded, and of every one evaluated since.
type ImageNote struct {
	Stack    string            `json:"stack"`
	Deployed []config.ImageRef `json:"deployed,omitempty"`
	Since    []config.ImageRef `json:"since,omitempty"`
}

// NoteImages adds the images a stack's recipe names to its note. deployed says
// that recipe's up succeeded, so that those of the ones before it are let go.
// With no images and deployed, the stack is gone and keeps none.
func (s *State) NoteImages(ctx context.Context, stack string, refs []config.ImageRef, deployed bool) error {
	ctx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	key := s.lockKey("image-note", stack)
	lock, err := stacklock.AcquireAt(ctx, s.dir, key)
	if err != nil {
		return ErrRequestState
	}
	defer lock.Release()
	name := "images-" + nameFor(key)
	note := ImageNote{}
	data, err := s.readFile(name, maxImageNote)
	if err == nil {
		err = json.Unmarshal(data, &note)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return ErrRequestState
	}
	note.Stack = stack
	if deployed {
		note.Deployed, note.Since = refs, nil
	} else {
		for _, ref := range refs {
			if !slices.Contains(note.Deployed, ref) && !slices.Contains(note.Since, ref) {
				note.Since = append(note.Since, ref)
			}
		}
	}
	if data, err = json.Marshal(note); err != nil || len(data) > maxImageNote || s.replace(name, data) != nil {
		return ErrRequestState
	}
	return nil
}

// ImageNotes is the note of every stack that has one.
func (s *State) ImageNotes() ([]ImageNote, error) {
	files, err := s.all("images-", maxImageNote)
	if err != nil {
		return nil, err
	}
	out := make([]ImageNote, len(files))
	for i, data := range files {
		if json.Unmarshal(data, &out[i]) != nil || out[i].Stack == "" {
			return nil, ErrRequestState
		}
	}
	return out, nil
}

// AllSnapshots is the snapshot records of every stack on every engine.
func (s *State) AllSnapshots() ([][]byte, error) { return s.all("snapshots-", maxSnapshotRecords) }

// all reads every file whose name is prefix, something and ".json".
func (s *State) all(prefix string, limit int64) ([][]byte, error) {
	names, err := s.names()
	if err != nil {
		return nil, ErrRequestState
	}
	var out [][]byte
	for _, name := range names {
		rest, ours := strings.CutPrefix(name, prefix)
		if !ours || !strings.HasSuffix(rest, ".json") {
			continue
		}
		data, err := s.readFile(name, limit)
		if err != nil {
			return nil, ErrRequestState
		}
		out = append(out, data)
	}
	return out, nil
}
