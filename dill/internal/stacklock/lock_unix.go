//go:build linux || darwin

// Package stacklock provides an unwired, local advisory locking primitive.
// It does not define stack identity or protect any Dill operation by itself.
package stacklock

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

// Lock holds an advisory lock on a persistent file. It must not be copied.
type Lock struct{ file *os.File }

// Acquire waits for key in dir. dir must be an existing absolute, trusted,
// shared local directory, inaccessible to untrusted writers. All participants
// must derive exactly the same key and never unlink or replace lock files,
// except as RemoveAt says.
// A deadline is mandatory; while waiting for the lock, cancellation and
// deadline expiry return ctx.Err(). The deadline does not bound filesystem
// calls, which may block or fail independently of the context.
// This primitive does not qualify filesystems, directories, or identities.
func Acquire(ctx context.Context, dir string, key [32]byte) (*Lock, error) {
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("stack lock requires a deadline")
	}
	if !filepath.IsAbs(dir) {
		return nil, errors.New("stack lock directory must be absolute")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return acquire(ctx, func(name string) (int, error) {
		return unix.Open(filepath.Join(dir, name), unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	}, key, unix.LOCK_EX, true)
}

// AcquireAt is Acquire relative to an already opened, trusted directory. The
// caller owns dir and must keep it open until AcquireAt returns. Relative opens
// keep coordination on the same directory inode if its pathname is replaced.
func AcquireAt(ctx context.Context, dir *os.File, key [32]byte) (*Lock, error) {
	return acquireAt(ctx, dir, key, unix.LOCK_EX)
}

// AcquireSharedAt is AcquireAt for a lock that any number of holders share, and
// that only an exclusive holder keeps them from.
func AcquireSharedAt(ctx context.Context, dir *os.File, key [32]byte) (*Lock, error) {
	return acquireAt(ctx, dir, key, unix.LOCK_SH)
}

func acquireAt(ctx context.Context, dir *os.File, key [32]byte, mode int) (*Lock, error) {
	if dir == nil {
		return nil, errors.New("missing lock directory")
	}
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("stack lock requires a deadline")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return acquire(ctx, func(name string) (int, error) {
		return unix.Openat(int(dir.Fd()), name, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	}, key, mode, true)
}

func acquire(ctx context.Context, open func(string) (int, error), key [32]byte, mode int, wait bool) (*Lock, error) {
	name := lockName(key)
	var fd int
	var f *os.File
	var stat unix.Stat_t
	for {
		var err error
		if fd, err = open(name); err != nil {
			return nil, fmt.Errorf("open stack lock: %w", err)
		}
		f = os.NewFile(uintptr(fd), name)
		if err := unix.Fstat(fd, &stat); err != nil {
			f.Close()
			return nil, fmt.Errorf("stat stack lock: %w", err)
		}
		if stat.Nlink > 0 {
			break
		}
		f.Close() // removed by RemoveAt since it was opened
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 {
		f.Close()
		return nil, errors.New("stack lock is not a private operator-owned regular file")
	}
	for {
		if err := ctx.Err(); err != nil {
			f.Close()
			return nil, err
		}
		err = unix.Flock(fd, mode|unix.LOCK_NB)
		if err == nil {
			if err := ctx.Err(); err != nil {
				unix.Flock(fd, unix.LOCK_UN)
				f.Close()
				return nil, err
			}
			return &Lock{file: f}, nil
		}
		if err != unix.EWOULDBLOCK && err != unix.EAGAIN && err != unix.EINTR {
			f.Close()
			return nil, fmt.Errorf("acquire stack lock: %w", err)
		}
		if !wait && err != unix.EINTR {
			f.Close()
			return nil, ErrBusy
		}
		timer := time.NewTimer(20 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			f.Close()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

// ErrBusy means another holder has the lock.
var ErrBusy = errors.New("stack lock is held")

// TryAcquireAt is AcquireAt without waiting: a held lock is ErrBusy.
func TryAcquireAt(dir *os.File, key [32]byte) (*Lock, error) {
	return tryAcquireAt(dir, key, unix.LOCK_EX)
}

// TryAcquireSharedAt is AcquireSharedAt without waiting.
func TryAcquireSharedAt(dir *os.File, key [32]byte) (*Lock, error) {
	return tryAcquireAt(dir, key, unix.LOCK_SH)
}

func tryAcquireAt(dir *os.File, key [32]byte, mode int) (*Lock, error) {
	if dir == nil {
		return nil, errors.New("missing lock directory")
	}
	return acquire(context.Background(), func(name string) (int, error) {
		return unix.Openat(int(dir.Fd()), name, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	}, key, mode, false)
}

// ExistsAt reports whether a lock for key was ever taken in dir.
func ExistsAt(dir *os.File, key [32]byte) bool {
	var stat unix.Stat_t
	return dir != nil && unix.Fstatat(int(dir.Fd()), lockName(key), &stat, unix.AT_SYMLINK_NOFOLLOW) == nil
}

// RemoveAt removes the lock file for key, held or not. From then on the lock
// excludes nobody: another process may hold the old file while a third locks a
// new one. It is only for a key whose lock no longer guards anything.
func RemoveAt(dir *os.File, key [32]byte) error {
	return unix.Unlinkat(int(dir.Fd()), lockName(key), 0)
}

func lockName(key [32]byte) string { return hex.EncodeToString(key[:]) + ".lock" }

// Release unlocks without removing the persistent lock file. Do not call
// concurrently or use the lock after release.
func (l *Lock) Release() error {
	if l == nil || l.file == nil {
		return errors.New("stack lock already released")
	}
	f := l.file
	l.file = nil
	err := unix.Flock(int(f.Fd()), unix.LOCK_UN)
	closeErr := f.Close()
	return errors.Join(err, closeErr)
}
