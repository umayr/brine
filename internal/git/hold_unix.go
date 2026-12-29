//go:build linux || darwin

package git

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/umayr/brine/internal/durable"
)

// marker is the file in .git that says Brine's Git is writing in the checkout.
// Every Git process Brine starts there inherits its lock, so the lock is free
// only once all of them are gone, also after Brine itself stopped.
const marker = "brine.lock"

type holdKey struct{}

type hold struct {
	file *os.File
	// cut means a command was stopped, so it may have left lock files.
	cut bool
}

// holdCheckout is called before Git writes in the checkout at repoDir. It
// removes the lock files a stopped Git of Brine left, and refuses when an
// index.lock cannot be known to be such a leftover. done is called after the
// last command.
func holdCheckout(ctx context.Context, repoDir string) (context.Context, func(), error) {
	none := func() {}
	gitDir, err := filepath.Abs(filepath.Join(repoDir, ".git"))
	if err != nil {
		return ctx, none, err
	}
	if info, err := os.Lstat(gitDir); err != nil || !info.IsDir() {
		return ctx, none, nil // Git says what is wrong with it
	}
	f, err := os.OpenFile(filepath.Join(gitDir, marker), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return ctx, none, fmt.Errorf("the checkout cannot be written: %w", err)
	}
	fail := func(err error) (context.Context, func(), error) {
		_ = f.Close()
		return ctx, none, err
	}
	if err := lockSoon(ctx, f); err != nil {
		return fail(errors.New("an earlier Git command of Brine is still running in this checkout; try again when it ends"))
	}
	info, err := f.Stat()
	if err != nil {
		return fail(err)
	}
	if info.Size() > 0 {
		if err := removeLocks(gitDir); err != nil {
			return fail(fmt.Errorf("a stopped Git command left a lock file that cannot be removed: %w", err))
		}
	} else if lock := filepath.Join(gitDir, "index.lock"); !missing(lock) {
		return fail(fmt.Errorf("%s is there, so another Git process may be using the checkout; if none is, remove that file", lock))
	}
	if _, err := f.WriteAt([]byte("writing\n"), 0); err != nil {
		return fail(fmt.Errorf("the checkout cannot be written: %w", err))
	}
	if err := durable.Sync(f); err != nil {
		return fail(fmt.Errorf("the checkout cannot be written: %w", err))
	}
	h := &hold{file: f}
	return context.WithValue(ctx, holdKey{}, h), func() {
		// Only closed, never unlocked: a process still running keeps the lock.
		if !h.cut {
			_ = f.Truncate(0)
		}
		_ = f.Close()
	}, nil
}

// lockSoon takes the lock of f, and gives a lock that was just let go a second to
// be free. Any program that Brine starts holds a copy of its open files until it
// runs, so a lock can outlive the command it was for.
func lockSoon(ctx context.Context, f *os.File) error {
	for end := time.Now().Add(time.Second); ; {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(end) || ctx.Err() != nil {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func missing(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist)
}

// removeLocks removes the lock files Git makes while it writes.
func removeLocks(gitDir string) error {
	root, err := os.OpenRoot(gitDir)
	if err != nil {
		return err
	}
	defer root.Close()
	locks := []string{"index.lock", "HEAD.lock", "ORIG_HEAD.lock", "shallow.lock", "config.lock", "packed-refs.lock"}
	err = fs.WalkDir(root.FS(), "refs", func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(name, ".lock") {
			locks = append(locks, name)
		}
		return err
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, name := range locks {
		if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}
