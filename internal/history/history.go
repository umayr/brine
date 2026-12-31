// Package history keeps every version of a stack's source files, in a small
// private Git repository for each stack below Brine's data folder:
//
//	history/<stack>-<when it was made>/lock
//	history/<stack>-<when it was made>/1/          a bare repository
//	history/<stack>-<when it was made>/1/versions  what its versions are
//
// A version is a commit that "versions" records, one line of JSON for each, and
// nothing in a commit's message says what it is: a commit that was pushed is the
// person's own. The commits between two recorded ones, as a push of several
// leaves, are there for Git and are no versions. Lines are only ever added, each
// synced before its version counts, and the branch main is at the commit of the
// last one. Whoever holds the history alone puts main back there, and drops half
// a line, where a crash left them: that version was never confirmed.
//
// A repository is made whole under the name "new" and then renamed to its
// number, so one that has a number and no version is damaged, never empty.
// Clearing makes the next number and removes the one before it. Every command
// holds a lock on the file beside them.
package history

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/store"
)

var (
	// ErrOff means no history is kept or read on this machine. The error says why.
	ErrOff = errors.New("history is off")
	// ErrUnreadable means a stack's history is there and cannot be read. Nothing
	// is added to it, and it is not replaced.
	ErrUnreadable = errors.New("the stack's history cannot be read")
	// ErrNoVersion means a history has no version of that number, or no longer.
	ErrNoVersion = errors.New("the stack's history has no such version")
)

const (
	// Git 2.36 is the first that can sync all it writes.
	gitMajor, gitMinor = 2, 36

	// maxFiles and store.MaxFileBytes are what the editor lets a stack hold.
	maxFiles = 128

	// timeout ends a Git that hangs, such as on a disk that does not answer.
	timeout = time.Minute
)

// How says what made a version.
type How string

const (
	Browser    How = "browser"
	API        How = "api"
	Agent      How = "agent"
	UpdateRule How = "update-rule"
	Restore    How = "restore"
	Outside    How = "outside" // changed in the folder, not through Brine
	Pushed     How = "push"
	Proposed   How = "proposal" // a person's, which an owner accepted
)

// File is one source file.
type File struct {
	Content    []byte
	Executable bool
}

// Version describes a kept version. Numbers go up by one and are never used
// again: clearing leaves the newest version its number.
type Version struct {
	Number     int    `json:"number"`
	Digest     string `json:"digest"` // of the files and the entrypoint
	Entrypoint string `json:"entrypoint"`
	By         string `json:"by,omitempty"`
	How        How    `json:"how"`
	From       int    `json:"from,omitempty"` // the version a restore brought back
	// AcceptedBy is who accepted a proposal, whose author By is.
	AcceptedBy string    `json:"accepted_by,omitempty"`
	At         time.Time `json:"at"`
	// Subject is that of the last commit of a push, in its writer's words.
	Subject string `json:"subject,omitempty"`

	// Changed is how many files differ from the version before it, and of the first
	// one how many it has. Only List sets it.
	Changed int `json:"-"`
}

// History keeps the versions of every stack.
type History struct {
	dir    string
	stacks *store.FSStore
	git    *git.Runner
	ready  atomic.Bool
	// writers counts those who hold or wait for a repository to change it. A
	// reader that a client drives waits for them, so that it cannot starve them.
	writers atomic.Int32

	// Name is what a commit's first line calls the person who made a version. Set
	// it before the first version is kept; nil uses Version.By as it is.
	Name func(by string) string
}

// Open returns the history in dataDir, after removing what a crash left there: a
// stack where that fails is logged, and its next Keep tries again. Nothing is
// made before the first version is kept.
func Open(ctx context.Context, dataDir string, stacks *store.FSStore, run *git.Runner) *History {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	h := &History{dir: filepath.Join(dataDir, "history"), stacks: stacks, git: run}
	folders, err := os.ReadDir(h.dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("the history of the stacks cannot be read", "error", err)
	}
	for _, stack := range folders {
		if !stack.IsDir() {
			continue
		}
		if strings.HasPrefix(stack.Name(), incomingPrefix) {
			// What a push that was cut off received.
			if err := os.RemoveAll(filepath.Join(h.dir, stack.Name())); err != nil {
				slog.Warn("what a push left could not be removed", "error", err)
			}
			continue
		}
		r, err := h.hold(ctx, filepath.Join(h.dir, stack.Name()), unix.LOCK_EX)
		if err != nil {
			slog.Warn("a stack's history could not be tidied", "history", stack.Name(), "error", err)
			continue
		}
		r.release()
	}
	return h
}

// Available is nil, or an ErrOff that says why there is no history.
func (h *History) Available(ctx context.Context) error {
	if h.ready.Load() {
		return nil
	}
	out, err := h.git.Isolated(ctx, h.dir, nil, nil, "version")
	if err != nil {
		return fmt.Errorf("%w: Git is not installed, or does not run", ErrOff)
	}
	var major, minor int
	if _, err := fmt.Sscanf(string(out), "git version %d.%d", &major, &minor); err != nil {
		return fmt.Errorf("%w: the version of Git is unknown", ErrOff)
	}
	if major < gitMajor || major == gitMajor && minor < gitMinor {
		return fmt.Errorf("%w: it needs Git %d.%d or later, and this machine has %d.%d", ErrOff, gitMajor, gitMinor, major, minor)
	}
	h.ready.Store(true)
	return nil
}

// Keep adds files, all there are, as the stack's newest version and returns it.
// Of v it takes Entrypoint, By, How, From and AcceptedBy. Where the newest version has the
// same files and entrypoint, that one is returned and nothing is added. After an
// error it can be repeated.
func (h *History) Keep(ctx context.Context, stack *store.Stack, v Version, files map[string]File) (Version, error) {
	if err := check(v.Entrypoint, files); err != nil {
		return Version{}, fmt.Errorf("the version was not kept: %w", err)
	}
	v.Digest, v.At = digest(v.Entrypoint, files), time.Now().UTC()
	err := h.locked(ctx, stack, unix.LOCK_EX, func(ctx context.Context, r *repository) error {
		if r.dir == "" {
			v.Number = 1
			return r.create(ctx, v, files)
		}
		newest, err := r.newest(ctx)
		if err != nil {
			return err
		}
		if newest.Digest == v.Digest {
			v = newest.Version
			return nil
		}
		v.Number = newest.Number + 1
		if err := r.write(ctx, r.dir, newest.id, v, files); err != nil {
			return err
		}
		r.repack(ctx)
		return nil
	})
	if err != nil {
		return Version{}, fmt.Errorf("the version was not kept: %w", err)
	}
	return v, nil
}

// List returns at most limit versions, newest first, after the first skip, or all
// of them where limit is -1. A stack without a history has none.
func (h *History) List(ctx context.Context, stack *store.Stack, skip, limit int) (list []Version, err error) {
	err = h.locked(ctx, stack, unix.LOCK_SH, func(ctx context.Context, r *repository) error {
		if r.dir == "" {
			return nil
		}
		commits, err := r.log(ctx, skip, limit)
		for _, c := range commits {
			c.Changed = c.changed
			list = append(list, c.Version)
		}
		return err
	})
	return list, err
}

// Read returns a version and its files.
func (h *History) Read(ctx context.Context, stack *store.Stack, number int) (v Version, files map[string]File, err error) {
	err = h.locked(ctx, stack, unix.LOCK_SH, func(ctx context.Context, r *repository) error {
		c, err := r.find(ctx, number)
		if err != nil {
			return err
		}
		v = c.Version
		files, err = r.files(ctx, c)
		return err
	})
	return v, files, err
}

// Clear removes every version but the newest, and their content from the disk.
// The new history takes over in one step. An error after that step says that the
// old content is still there; the next Keep, Clear or Open removes it.
func (h *History) Clear(ctx context.Context, stack *store.Stack) error {
	return h.locked(ctx, stack, unix.LOCK_EX, func(ctx context.Context, r *repository) error {
		if r.dir == "" {
			return nil
		}
		newest, err := r.newest(ctx)
		if err != nil {
			return err
		}
		files, err := r.files(ctx, newest)
		if err != nil {
			return err
		}
		if err := r.create(ctx, newest.Version, files); err != nil {
			return fmt.Errorf("the history was not cleared: %w", err)
		}
		return r.removeLeftovers()
	})
}

// locked calls do with the stack's repository, held for the time of the call.
func (h *History) locked(ctx context.Context, stack *store.Stack, how int, do func(context.Context, *repository) error) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := h.Available(ctx); err != nil {
		return err
	}
	if err := store.ValidateStackID(stack.ID); err != nil {
		return err
	}
	if stack.CreatedAt.IsZero() {
		return fmt.Errorf("stack %q does not say when it was made, so its history cannot be told from another's", stack.Name)
	}
	// A stack made again under the name was made at another time.
	folder := filepath.Join(h.dir, string(stack.ID)+"-"+stack.CreatedAt.UTC().Format(stamp))
	if how == unix.LOCK_EX {
		h.writers.Add(1)
		defer h.writers.Add(-1)
		if err := os.MkdirAll(folder, 0o700); err != nil {
			return err
		}
	}
	r, err := h.hold(ctx, folder, how)
	if errors.Is(err, fs.ErrNotExist) {
		if how == unix.LOCK_EX {
			return store.ErrStackNotFound // deleted since the folder was made
		}
		return do(ctx, &repository{})
	}
	if err != nil {
		return err
	}
	defer r.release()
	return do(ctx, r)
}

// check refuses what Git cannot hold, and more than a stack may have.
func check(entrypoint string, files map[string]File) error {
	if !utf8.ValidString(entrypoint) {
		return fmt.Errorf("the entrypoint %q is not text", entrypoint)
	}
	size := 0
	for _, name := range slices.Sorted(maps.Keys(files)) {
		size += len(files[name].Content)
		parts := strings.Split(name, "/")
		for i, part := range parts {
			if part == "" || part == "." || part == ".." || strings.EqualFold(part, ".git") || strings.Contains(part, "\x00") {
				return fmt.Errorf("Git cannot hold a file named %q", name)
			}
			if _, file := files[strings.Join(parts[:i], "/")]; file {
				return fmt.Errorf("%q is in a folder that is also a file", name)
			}
		}
	}
	if len(files) > maxFiles || size > store.MaxFileBytes {
		return fmt.Errorf("a stack has at most %d files and %d MiB", maxFiles, store.MaxFileBytes>>20)
	}
	return nil
}

// digest is hostdeploy's Digests.Files of the same files, so that a deploy's
// record says which version it was of.
func digest(entrypoint string, files map[string]File) string {
	sum := sha256.New()
	fmt.Fprintf(sum, "%q\n", entrypoint)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		fmt.Fprintf(sum, "%q %q %t %q %x\n", name, tar.TypeReg, files[name].Executable, "", sha256.Sum256(files[name].Content))
	}
	return hex.EncodeToString(sum.Sum(nil))
}
