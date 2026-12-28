//go:build unix

package orchestrator

import "golang.org/x/sys/unix"

func freeSpace(path string) (uint64, bool) {
	var stat unix.Statfs_t
	if path == "" || unix.Statfs(path, &stat) != nil || stat.Blocks == 0 {
		return 0, false
	}
	return uint64(stat.Bavail) * uint64(stat.Bsize), true
}
