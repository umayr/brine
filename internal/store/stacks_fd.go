//go:build unix

package store

import "golang.org/x/sys/unix"

func (s *FSStore) stacksFD() (int, error) {
	root, err := unix.Open(s.dataDir, unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return -1, err
	}
	defer unix.Close(root)
	return unix.Openat(root, "stacks", unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
}
