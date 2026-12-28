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

// Unreadable lists the stacks whose data cannot be read.
func (s *FSStore) Unreadable() ([]UnreadableStack, error) {
	_, out, err := s.ListAll()
	return out, err
}

// ListAll is List and Unreadable from one reading of the stacks, for a caller
// that needs both. A folder of stacks that cannot be read, or is missing, is an
// error, as it is to Unreadable.
func (s *FSStore) ListAll() ([]*Stack, []UnreadableStack, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	entries, err := os.ReadDir(filepath.Join(s.dataDir, "stacks"))
	if err != nil {
		return nil, nil, fmt.Errorf("read stacks dir: %w", err)
	}
	stacks := make([]*Stack, 0, len(entries))
	var broken []UnreadableStack
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || ValidateStackName(name) != nil {
			continue
		}
		stack, err := s.readMeta(name)
		if err != nil {
			broken = append(broken, UnreadableStack{name, errors.Is(err, ErrStackUnreadable)})
			continue
		}
		stacks = append(stacks, stack)
	}
	return stacks, broken, nil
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
