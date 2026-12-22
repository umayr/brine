//go:build linux || darwin

package projectsnapshot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"golang.org/x/sys/unix"
)

// The registry names the deployment journals that may reference trees in a
// staging root, so maintenance cannot silently overlook one. It and its
// replacement file are the only non-stage entries admission accepts.
const (
	registryName    = ".journals"
	registryPending = ".journals.pending"
	registryLimit   = 64 << 10
)

var ErrRegistry = errors.New("journal registry unavailable")

type registry struct {
	Version  int      `json:"version"`
	Journals []string `json:"journals"`
}

// RegisterJournal durably records that the journal in this directory may
// reference trees in root. It waits for the admission lock until ctx ends.
func RegisterJournal(ctx context.Context, root, journal string) error {
	return updateRegistry(ctx, root, journal, func(journals []string) ([]string, error) {
		if slices.Contains(journals, journal) {
			return journals, nil
		}
		return append(journals, journal), nil
	})
}

// ForgetJournal removes a stale entry. removable runs under the admission lock
// and refuses a journal that is still there.
func ForgetJournal(ctx context.Context, root, journal string, removable func() error) error {
	return updateRegistry(ctx, root, journal, func(journals []string) ([]string, error) {
		i := slices.Index(journals, journal)
		if i < 0 {
			return nil, errors.New("journal is not registered")
		}
		if err := removable(); err != nil {
			return nil, err
		}
		return slices.Delete(journals, i, i+1), nil
	})
}

func updateRegistry(ctx context.Context, root, journal string, change func([]string) ([]string, error)) error {
	if !filepath.IsAbs(journal) || filepath.Clean(journal) != journal {
		return errors.New("journal directory must be a clean absolute path")
	}
	fd, _, _, err := privateDir(root)
	if err != nil {
		return errors.New("staging root unavailable")
	}
	defer unix.Close(fd)
	for {
		err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
			return ErrRegistry
		}
		select {
		case <-ctx.Done():
			return ErrStagingBusy
		case <-time.After(20 * time.Millisecond):
		}
	}
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil {
		return ErrRegistry
	}
	old, err := readRegistry(fd, st)
	if err != nil {
		return err
	}
	next, err := change(slices.Clone(old))
	if err != nil {
		return err
	}
	if slices.Equal(old, next) {
		// An earlier writer may have renamed without a durable sync.
		return unix.Fsync(fd)
	}
	body, err := json.Marshal(registry{1, next})
	if err != nil || len(body) > registryLimit {
		return ErrRegistry
	}
	// Under the lock, a leftover replacement file belongs to no live writer.
	if err := unix.Unlinkat(fd, registryPending, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return ErrRegistry
	}
	pending, err := unix.Openat(fd, registryPending, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return ErrRegistry
	}
	f := os.NewFile(uintptr(pending), registryPending)
	_, writeErr := f.Write(body)
	if errors.Join(writeErr, f.Sync(), f.Close()) != nil ||
		unix.Renameat(fd, registryPending, fd, registryName) != nil || unix.Fsync(fd) != nil {
		return ErrRegistry
	}
	return nil
}

// readRegistry returns no journals when none was ever registered.
func readRegistry(rootfd int, root unix.Stat_t) ([]string, error) {
	fd, err := unix.Openat(rootfd, registryName, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	if err != nil {
		return nil, ErrRegistry
	}
	f := os.NewFile(uintptr(fd), registryName)
	defer f.Close()
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&077 != 0 || st.Uid != root.Uid {
		return nil, ErrRegistry
	}
	body, err := io.ReadAll(io.LimitReader(f, registryLimit+1))
	var r registry
	if err != nil || len(body) > registryLimit || json.Unmarshal(body, &r) != nil || r.Version != 1 {
		return nil, ErrRegistry
	}
	return r.Journals, nil
}

// registryEntry reports whether name is a registry file, which must be a
// private regular file.
func registryEntry(rootfd int, name string, root unix.Stat_t) (bool, error) {
	if name != registryName && name != registryPending {
		return false, nil
	}
	st, err := admissionStat(rootfd, name, root)
	if err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
		return true, ErrStagingInventory
	}
	return true, nil
}
