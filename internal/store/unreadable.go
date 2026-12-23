package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrStackUnreadable is a stack's folder whose metadata is missing or damaged,
// such as one left half made or half deleted.
var ErrStackUnreadable = errors.New("stack data cannot be read")

// UnreadableStack is a stack that List cannot describe. Removable is set when
// its data is missing or damaged, and not merely out of reach for now.
type UnreadableStack struct {
	Name      string
	Removable bool
}

// UnreadableStacks is a store that names the stacks List leaves out, and
// deletes one of them.
type UnreadableStacks interface {
	Unreadable() ([]UnreadableStack, error)
	DeleteUnreadable(name string) error
}

// Unreadable lists the stacks whose data cannot be read.
func (s *FSStore) Unreadable() ([]UnreadableStack, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	entries, err := os.ReadDir(filepath.Join(s.dataDir, "stacks"))
	if err != nil {
		return nil, fmt.Errorf("read stacks dir: %w", err)
	}
	var out []UnreadableStack
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || ValidateStackName(name) != nil {
			continue
		}
		if _, err := s.readMeta(name); err != nil {
			out = append(out, UnreadableStack{name, errors.Is(err, ErrStackUnreadable)})
		}
	}
	return out, nil
}

// DeleteUnreadable removes the folder of a stack whose data is missing or
// damaged. One that can be read is deleted by Delete, and one that cannot be
// reached for now is left alone. No event is recorded: nothing says which
// stack it was.
func (s *FSStore) DeleteUnreadable(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch _, err := s.readMeta(name); {
	case err == nil:
		return fmt.Errorf("stack %q can be read; delete it from its page", name)
	case !errors.Is(err, ErrStackUnreadable):
		return err
	}
	if err := os.RemoveAll(s.stackDir(name)); err != nil {
		return err
	}
	return s.syncInventory()
}
