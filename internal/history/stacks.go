package history

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/umayr/brine/internal/store"
)

// saveTime is the longest that a save waits for its history, before and after it.
const saveTime = 3 * time.Second

// Now is what a workspace stack holds, as the next Keep would take it: its
// version has only a Digest and an Entrypoint. An error says why that cannot be
// kept.
func (h *History) Now(stack *store.Stack) (Version, map[string]File, error) {
	source, err := h.stacks.Source(stack.ID)
	if err != nil {
		return Version{}, nil, err
	}
	return asVersion(stack, source)
}

// Left is Now of a stack of which recorded files may be missing: what there is
// without them, and their names.
func (h *History) Left(stack *store.Stack) (Version, map[string]File, []string, error) {
	source, missing, err := h.stacks.SourceLeft(stack.ID)
	if err != nil {
		return Version{}, nil, nil, err
	}
	v, files, err := asVersion(stack, source)
	return v, files, missing, err
}

func asVersion(stack *store.Stack, source map[string]string) (Version, map[string]File, error) {
	files := make(map[string]File, len(source))
	for name, text := range source {
		files[name] = File{Content: []byte(text)}
	}
	entrypoint := stack.EffectiveEntrypoint()
	return Version{Entrypoint: entrypoint, Digest: digest(entrypoint, files)}, files, check(entrypoint, files)
}

// KeepNow is Keep of what the stack holds.
func (h *History) KeepNow(ctx context.Context, stack *store.Stack, v Version) (Version, error) {
	now, files, err := h.Now(stack)
	if err != nil {
		return Version{}, err
	}
	v.Entrypoint = now.Entrypoint
	return h.Keep(ctx, stack, v, files)
}

// Saved keeps what a save has left in a workspace stack. The save stands whether
// or not that works; the next one keeps what this one could not. The caller keeps
// others from changing the stack, here and in Saving. A nil History keeps nothing.
func (h *History) Saved(ctx context.Context, id store.StackID, by string, how How) {
	h.SavedAs(ctx, id, Version{By: by, How: how})
}

// SavedAs is Saved for a version with more to say than who and how.
func (h *History) SavedAs(ctx context.Context, id store.StackID, v Version) {
	if h == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTime)
	defer cancel()
	stack, err := h.stacks.Get(id)
	if err == nil && stack.Git == nil {
		_, err = h.KeepNow(ctx, stack, v)
	}
	if err != nil && !errors.Is(err, ErrOff) {
		name := string(id) // of one that cannot be read
		if stack != nil {
			name = stack.Name
		}
		slog.Warn("a stack's files were not kept as a version", "stack", name, "error", err)
	}
}

// Saving is called before a save. It keeps what was changed outside Brine, and
// returns the call of Saved for after the save.
func (h *History) Saving(ctx context.Context, id store.StackID, by string, how How) (saved func()) {
	h.Saved(ctx, id, "", Outside)
	return func() { h.Saved(ctx, id, by, how) }
}

// stamp is when a stack was made, as its folder's name has it.
const stamp = "20060102T150405.000000000Z"

// Remove deletes the whole history of a stack that was deleted, and of any other
// that had its ID before. The caller holds the stack.
func (h *History) Remove(ctx context.Context, id store.StackID) error {
	entries, err := os.ReadDir(h.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	for _, e := range entries {
		made, ok := strings.CutPrefix(e.Name(), string(id)+"-")
		if _, bad := time.Parse(stamp, made); !ok || bad != nil {
			continue
		}
		folder := filepath.Join(h.dir, e.Name())
		// A Git that was left running still writes there. One that is damaged goes too.
		if r, held := h.hold(ctx, folder, unix.LOCK_EX); held == nil {
			defer r.release()
		}
		err = errors.Join(err, os.RemoveAll(folder))
	}
	return err
}
