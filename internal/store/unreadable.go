package store

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// ErrStackUnreadable is a stack's folder whose metadata is missing or damaged,
// such as one left half made or half deleted.
var ErrStackUnreadable = errors.New("stack data cannot be read")

// UnreadableStack is a stack that List cannot describe. Name is its ID where
// nothing says what it was named. Removable is set when its data is missing or
// damaged, and not merely out of reach for now.
type UnreadableStack struct {
	ID        StackID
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
	folders, err := s.readFolders()
	if err != nil {
		return nil, nil, err
	}
	stacks := make([]*Stack, 0, len(folders))
	var broken []UnreadableStack
	for _, one := range folders {
		if one.err != nil {
			broken = append(broken, UnreadableStack{one.id, one.label(), errors.Is(one.err, ErrStackUnreadable)})
			continue
		}
		stacks = append(stacks, one.stack)
	}
	return stacks, broken, nil
}

// DeleteUnreadable removes the folder of a stack whose data is missing or
// damaged. One that can be read is deleted by Delete, and one that cannot be
// reached for now is left alone. No event is recorded: nothing says which
// stack it was.
func (s *FSStore) DeleteUnreadable(id StackID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch _, err := s.readMeta(id); {
	case err == nil:
		return errors.New("this stack can be read; delete it from its page")
	case !errors.Is(err, ErrStackUnreadable):
		return err
	}
	if err := os.RemoveAll(s.stackDir(id)); err != nil {
		return err
	}
	return s.syncInventory()
}

// stackFolder is one folder under stacks/.
type stackFolder struct {
	id    StackID
	name  string // empty when nothing says which name the stack has
	stack *Stack // nil when err is not
	err   error
}

// label is the folder's name, or its ID where nothing says that.
func (f stackFolder) label() string { return cmp.Or(f.name, string(f.id)) }

// scan reads every stack, of which there are none without a folder of stacks.
func (s *FSStore) scan() ([]stackFolder, error) {
	folders, err := s.readFolders()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return folders, err
}

// readFolders reads every folder of a stack. Those that share a name, as a
// folder copied by hand would, are all unreadable, so that nothing acts on the
// wrong one.
func (s *FSStore) readFolders() ([]stackFolder, error) {
	entries, err := os.ReadDir(filepath.Join(s.dataDir, "stacks"))
	if err != nil {
		return nil, fmt.Errorf("read stacks dir: %w", err)
	}
	var out []stackFolder
	named := map[string]int{}
	for _, entry := range entries {
		one := stackFolder{id: StackID(entry.Name())}
		if !entry.IsDir() || ValidateStackID(one.id) != nil {
			continue
		}
		if one.stack, one.err = s.readMeta(one.id); one.err == nil {
			one.name = one.stack.Name
		} else {
			one.name = s.lastName(one.id)
		}
		named[one.name]++
		out = append(out, one)
	}
	for i := range out {
		if one := &out[i]; one.err == nil && named[one.name] > 1 {
			one.stack, one.err = nil, fmt.Errorf("two stacks are named %q", one.name)
		}
	}
	return out, nil
}

// lastName is the name of a stack whose data cannot be read: what its metadata
// still says, or else its ID where that is a name, as of a stack made before
// stacks had IDs.
func (s *FSStore) lastName(id StackID) string {
	if fd, err := s.stackFD(id); err == nil {
		data, err := readWorkspaceFile(fd, "meta.json")
		_ = unix.Close(fd)
		var meta struct{ Name string }
		if err == nil && json.Unmarshal(data, &meta) == nil && ValidateStackName(meta.Name) == nil {
			return meta.Name
		}
	}
	if ValidateStackName(string(id)) == nil {
		return string(id)
	}
	return ""
}

// nameFree refuses a name for a new stack that a stack has. except is the folder
// the new stack is being made in. A folder that does not say its name takes none,
// as it would else take them all.
func (s *FSStore) nameFree(name string, except StackID) error {
	folders, err := s.scan()
	if err != nil {
		return err
	}
	for _, one := range folders {
		if one.id != except && one.name == name {
			return &ExistsError{name}
		}
	}
	return nil
}
