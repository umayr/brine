//go:build unix

// Package durable waits for what Brine wrote to be on the disk.
//
// A test binary does not wait. The tests write thousands of files into folders
// that are thrown away, and waiting for the disk was most of the time they
// took. No test can tell the difference, as none cuts the power: a process that
// a test kills leaves what it wrote with the system. Only go test makes a
// program that testing.Testing answers true in, so nothing can turn the waiting
// off in a program that is built to run.
package durable

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

var skip = testing.Testing()

// Sync is f.Sync.
func Sync(f *os.File) error {
	if skip {
		// A file that is closed is still an error.
		_, err := f.Stat()
		return err
	}
	return f.Sync()
}

// Fsync is unix.Fsync.
func Fsync(fd int) error {
	if skip {
		var info unix.Stat_t
		return unix.Fstat(fd, &info)
	}
	return unix.Fsync(fd)
}

// Everything is unix.Sync: all that was written, by anyone.
func Everything() {
	if !skip {
		unix.Sync()
	}
}

// GitFsync is the value of Git's core.fsync.
func GitFsync() string {
	if skip {
		return "none"
	}
	return "all"
}
