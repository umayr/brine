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
// nothing says what it was named. Host is "" and HostUnknown set where nothing
// says the host: Find then gives this folder for any host that has no stack of
// the name that can be read. Removable is set when its data is missing or
// damaged, and not merely out of reach for now.
type UnreadableStack struct {
	ID        StackID
	Name      string
	Host      string
	Removable bool
	// HostUnknown: nothing says which host it is.
	HostUnknown bool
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
			broken = append(broken, UnreadableStack{one.id, one.label(), one.host, errors.Is(one.err, ErrStackUnreadable), one.anyHost})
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
	id   StackID
	name string // empty when nothing says which name the stack has
	host string // the paired host, "" for this machine
	// anyHost: nothing says which host it is, so it may be any.
	anyHost bool
	stack   *Stack // nil when err is not
	err     error
}

// on reports whether the stack is, or may be, on host.
func (f stackFolder) on(host string) bool { return f.anyHost || f.host == host }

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

// readFolders reads every folder of a stack. Those that share a name on a host,
// as a folder copied by hand would, are all unreadable, so that nothing acts on
// the wrong one. One whose host is not known may be on any, so no new stack
// takes its name, but it makes none that can be read unreadable: that one got
// the name while the other still said it was elsewhere.
func (s *FSStore) readFolders() ([]stackFolder, error) {
	entries, err := os.ReadDir(filepath.Join(s.dataDir, "stacks"))
	if err != nil {
		return nil, fmt.Errorf("read stacks dir: %w", err)
	}
	var out []stackFolder
	named := map[[2]string]int{}
	for _, entry := range entries {
		one := stackFolder{id: StackID(entry.Name())}
		if !entry.IsDir() || ValidateStackID(one.id) != nil {
			continue
		}
		if one.stack, one.err = s.readMeta(one.id); one.err == nil {
			one.name, one.host = one.stack.Name, one.stack.Host
		} else {
			one.name, one.host, one.anyHost = s.lastKnown(one.id)
		}
		if !one.anyHost {
			named[[2]string{one.host, one.name}]++
		}
		out = append(out, one)
	}
	for i := range out {
		if one := &out[i]; one.err == nil && named[[2]string{one.host, one.name}] > 1 {
			one.stack, one.err = nil, fmt.Errorf("two stacks are named %q", one.name)
		}
	}
	return out, nil
}

// lastKnown is the name and host of a stack whose data cannot be read: what its
// metadata still says. Without that the name is its ID where that is a name, as
// of a stack made before stacks had IDs, and the host is not known.
func (s *FSStore) lastKnown(id StackID) (name, host string, anyHost bool) {
	if fd, err := s.stackFD(id); err == nil {
		data, err := readWorkspaceFile(fd, "meta.json")
		_ = unix.Close(fd)
		var meta struct{ Name, Host string }
		if err == nil && json.Unmarshal(data, &meta) == nil && ValidateStackName(meta.Name) == nil {
			return meta.Name, meta.Host, false
		}
	}
	if ValidateStackName(string(id)) == nil {
		return string(id), "", true
	}
	return "", "", true
}

// NameFree refuses a name that a stack on host has, with an ExistsError. except
// is the stack that is to have it, if it is there already.
func (s *FSStore) NameFree(host, name string, except StackID) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.nameFree(host, name, except)
}

// nameFree is NameFree for a caller that holds the lock. A folder that does not
// say its name takes none, as it would else take them all.
func (s *FSStore) nameFree(host, name string, except StackID) error {
	if host != "" && !ValidHostID(host) {
		return fmt.Errorf("invalid host id")
	}
	folders, err := s.scan()
	if err != nil {
		return err
	}
	for _, one := range folders {
		if one.id != except && one.name == name && one.on(host) {
			return &ExistsError{name}
		}
	}
	if s.held != nil && s.held(host, name, except) {
		return &ExistsError{name}
	}
	return nil
}
