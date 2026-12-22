//go:build unix

package store

import (
	"golang.org/x/sys/unix"
)

// lockRoot takes the data directory's writer lock, which serializes source
// publication. Lock the trusted root inode, not a replaceable sidecar inode.
// Closing the returned descriptor releases the flock. This does not acquire
// s.mu, and it does not wait: a lock another process holds refuses.
func (s *FSStore) lockRoot() (int, error) {
	dir, err := unix.Open(s.dataDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, ErrSourceUnavailable
	}
	if err := unix.Flock(dir, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		unix.Close(dir)
		return -1, ErrSourceUnavailable
	}
	return dir, nil
}
