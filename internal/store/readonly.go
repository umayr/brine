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

// ListReadable is List for a tool that must not pass over what it cannot read:
// it also returns the names of stack folders whose metadata could not be read,
// which List skips.
func (s *FSStore) ListReadable() (stacks []*Stack, unreadable []string, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	entries, err := os.ReadDir(filepath.Join(s.dataDir, "stacks"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("read stacks dir: %w", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() || ValidateStackName(entry.Name()) != nil {
			continue
		}
		stack, err := s.readMeta(entry.Name())
		if err != nil {
			unreadable = append(unreadable, entry.Name())
			continue
		}
		stacks = append(stacks, stack)
	}
	return stacks, unreadable, nil
}
