package store

import (
	"fmt"
	"os"
	"path/filepath"
)

// OpenReadOnly opens an existing data directory for listing and reading
// stacks. Unlike NewFSStore it creates nothing and changes no permission, so
// it is safe beside a running Brine. The caller must not write through it.
func OpenReadOnly(dataDir string) (*FSStore, error) {
	for _, dir := range []string{dataDir, filepath.Join(dataDir, "stacks")} {
		info, err := os.Lstat(dir)
		if err != nil {
			return nil, fmt.Errorf("data directory unavailable")
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("unsafe data directory")
		}
	}
	return &FSStore{dataDir: dataDir}, nil
}
