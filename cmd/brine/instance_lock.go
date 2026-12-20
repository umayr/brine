package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// instanceLockName is the file in the data folder that a running Brine holds
// locked for its lifetime.
const instanceLockName = "brine.lock"

// lockInstance takes an exclusive, non-blocking lock on the data folder's lock
// file and writes this process's ID into it, so a second Brine on the same data
// folder refuses at once and names the first. The lock is held until the
// returned file is closed; the kernel releases it when the process ends, so a
// crash leaves no stale lock. The file is not inherited by child processes.
// The offline commands take it too, so they refuse while Brine runs. With
// create, a missing data folder is made (0700); without, it must exist.
// Brine v0.15.0 and older take no such lock and cannot be detected.
func lockInstance(dataDir string, create bool) (*os.File, error) {
	if create {
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			return nil, fmt.Errorf("the data folder %s cannot be created: %w", dataDir, err)
		}
	} else if info, err := os.Stat(dataDir); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("the data folder %s does not exist", dataDir)
	}
	path := filepath.Join(dataDir, instanceLockName)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("the data folder's lock file %s cannot be opened: %w", path, err)
	}
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("the data folder's lock file %s is not a regular file", path)
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		defer f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, fmt.Errorf("the data folder is in use by another Brine (pid %s)", holderPID(f))
		}
		return nil, fmt.Errorf("the data folder's lock file %s cannot be locked: %w", path, err)
	}
	if err := f.Truncate(0); err != nil {
		f.Close()
		return nil, fmt.Errorf("the data folder's lock file %s cannot be written: %w", path, err)
	}
	if _, err := f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0); err != nil {
		f.Close()
		return nil, fmt.Errorf("the data folder's lock file %s cannot be written: %w", path, err)
	}
	return f, nil
}

// holderPID is the process ID the lock's holder wrote, or "unknown" when it
// has not written one yet.
func holderPID(f *os.File) string {
	b, _ := io.ReadAll(io.NewSectionReader(f, 0, 32))
	pid := strings.TrimSpace(string(b))
	if n, err := strconv.Atoi(pid); err != nil || n <= 0 {
		return "unknown"
	}
	return pid
}
