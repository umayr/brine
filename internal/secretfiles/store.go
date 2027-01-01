package secretfiles

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/store"
)

const maxStoreSize = 4 << 20

var (
	ErrStore       = errors.New("secret bindings unavailable")
	ErrRevision    = errors.New("bindings changed; reload before saving")
	ErrBadBinding  = errors.New("invalid secret binding")
	ErrNoSuchEntry = errors.New("binding no longer exists")
	ErrTyped       = errors.New("the name has a typed value; remove it first")
)

// KindTyped marks a name whose value the owner typed.
const KindTyped secrets.Kind = "typed"

// MaxValue is the largest value Dill writes.
const MaxValue = 65536

// Binding is where one secret name's value comes from: a provider reference,
// or that it was typed. It holds no value.
type Binding struct {
	Connection string       `json:"connection"`
	Kind       secrets.Kind `json:"kind"`
	Path       string       `json:"path,omitempty"`   // Vault
	Folder     string       `json:"folder,omitempty"` // Infisical
	Key        string       `json:"key"`
	Revision   uint64       `json:"revision,omitempty"` // zero selects the current version
	Actor      string       `json:"actor"`
	UpdatedAt  time.Time    `json:"updated_at"`
	// Target and Confirmed are of a typed value: where it was written, and
	// whether that target said it was.
	Target    string `json:"target,omitempty"`
	Confirmed bool   `json:"confirmed,omitempty"`
}

// Typed reports whether the owner typed the value.
func (b Binding) Typed() bool { return b.Kind == KindTyped }

// Selector builds the provider reference. An unknown kind yields an invalid one.
func (b Binding) Selector() secrets.Selector {
	s := secrets.Selector{Version: secrets.SchemaVersion, Connection: b.Connection}
	switch b.Kind {
	case secrets.KindVault:
		s.Vault = &secrets.VaultSelector{Path: b.Path, Key: b.Key, Revision: b.Revision}
	case secrets.KindInfisical:
		s.Infisical = &secrets.InfisicalSelector{Folder: b.Folder, Key: b.Key, Revision: b.Revision}
	}
	return s
}

// Snapshot is one stack's bindings at a revision.
type Snapshot struct {
	Revision int64
	Bindings map[string]Binding
}

type stackEntry struct {
	CreatedAt string             `json:"created_at"`
	Revision  int64              `json:"revision"`
	Actor     string             `json:"actor"`
	UpdatedAt time.Time          `json:"updated_at"`
	Bindings  map[string]Binding `json:"bindings"`
}

// targetRecord remembers what Brine put on one target. It outlives the stack's
// bindings so deleted ones can still be removed. Names, owners and modes only.
type targetRecord struct {
	Written []string `json:"written,omitempty"`
	// Name is the stack's name the files were written under, which is how the
	// host knows them.
	Name string `json:"name,omitempty"`
	// CreatedAt scopes the requirements to one incarnation of the stack.
	CreatedAt string        `json:"created_at,omitempty"`
	Applied   []Requirement `json:"applied"`
	Request   string        `json:"request,omitempty"`
	Pending   []Requirement `json:"pending"`
}

type document struct {
	Stacks  map[store.StackID]stackEntry               `json:"stacks"`
	Targets map[store.StackID]map[string]*targetRecord `json:"targets"`
}

// Store persists bindings privately under the data directory. A single Brine
// process must own it. Nothing is created until the first write.
type Store struct {
	mu     sync.Mutex
	dir    string
	stacks *store.FSStore
}

func NewStore(dataDir string, stacks *store.FSStore) *Store {
	return &Store{dir: filepath.Join(dataDir, "managed-secrets"), stacks: stacks}
}

func (s *Store) read() (document, error) {
	d := document{Stacks: map[store.StackID]stackEntry{}, Targets: map[store.StackID]map[string]*targetRecord{}}
	info, err := os.Lstat(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return d, nil
	}
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return d, ErrStore
	}
	fd, err := unix.Open(filepath.Join(s.dir, "bindings.json"), unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, unix.ENOENT) {
		return d, nil
	}
	if err != nil {
		return d, ErrStore
	}
	f := os.NewFile(uintptr(fd), "bindings.json")
	defer f.Close()
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > maxStoreSize {
		return d, ErrStore
	}
	b, err := io.ReadAll(io.LimitReader(f, maxStoreSize+1))
	if err != nil || len(b) > maxStoreSize || json.Unmarshal(b, &d) != nil || d.Stacks == nil || d.Targets == nil {
		return d, ErrStore
	}
	return d, nil
}

func (s *Store) save(d document) error {
	b, err := json.Marshal(d)
	if err != nil || len(b) > maxStoreSize {
		return ErrStore
	}
	if err := os.Mkdir(s.dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return ErrStore
	}
	if ownerfile.Replace(filepath.Join(s.dir, "bindings.json"), b) != nil {
		return ErrStore
	}
	return nil
}

func (s *Store) identity(stack store.StackID) (string, error) {
	if s.stacks == nil {
		return "", ErrStore
	}
	item, err := s.stacks.Get(stack)
	if err != nil || item == nil || item.CreatedAt.IsZero() {
		return "", ErrStore
	}
	return item.CreatedAt.UTC().Format(time.RFC3339Nano), nil
}

// current returns the entry for this incarnation of the stack. A recreated
// stack keeps the revision counter but never inherits bindings.
func (s *Store) current(d document, stack store.StackID) (stackEntry, error) {
	entry, ok := d.Stacks[stack]
	if !ok {
		return stackEntry{}, nil
	}
	id, err := s.identity(stack)
	if err != nil {
		return stackEntry{}, err
	}
	if entry.CreatedAt != id {
		entry = stackEntry{Revision: entry.Revision}
	}
	return entry, nil
}

// Load returns a copy of the stack's bindings.
func (s *Store) Load(stack store.StackID) (Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.read()
	if err != nil {
		return Snapshot{}, err
	}
	entry, err := s.current(d, stack)
	if err != nil {
		return Snapshot{}, err
	}
	out := Snapshot{Revision: entry.Revision, Bindings: map[string]Binding{}}
	maps.Copy(out.Bindings, entry.Bindings)
	return out, nil
}

// Set saves (or with nil removes) one provider binding if expected is still
// current. A typed value is replaced or removed only as itself.
func (s *Store) Set(stack store.StackID, name string, expected int64, actor string, binding *Binding) error {
	if binding != nil {
		b := *binding
		if (b.Kind != secrets.KindVault && b.Kind != secrets.KindInfisical) || !secrets.ValidSelector(b.Selector()) {
			return ErrBadBinding
		}
		b.Target, b.Confirmed = "", false
		binding = &b
	}
	_, _, err := s.change(stack, name, expected, actor, func(old *Binding) (*Binding, error) {
		switch {
		case old != nil && old.Typed():
			return nil, ErrTyped
		case old == nil && binding == nil:
			return nil, ErrNoSuchEntry
		case binding == nil:
			return nil, nil
		}
		b := *binding
		b.Actor, b.UpdatedAt = actor, time.Now().UTC()
		return &b, nil
	})
	return err
}

// RemoveTyped removes a typed value's entry; the next operation removes its
// file.
func (s *Store) RemoveTyped(stack store.StackID, name string, expected int64, actor string) error {
	_, _, err := s.change(stack, name, expected, actor, func(old *Binding) (*Binding, error) {
		if old == nil || !old.Typed() {
			return nil, ErrNoSuchEntry
		}
		return nil, nil
	})
	return err
}

// replace puts entry under name, and returns what was there and the new
// revision.
func (s *Store) replace(stack store.StackID, name string, expected int64, actor string, entry *Binding) (*Binding, int64, error) {
	return s.change(stack, name, expected, actor, func(*Binding) (*Binding, error) {
		b := *entry
		b.Actor, b.UpdatedAt = actor, time.Now().UTC()
		return &b, nil
	})
}

// restore puts back what replace found.
func (s *Store) restore(stack store.StackID, name string, expected int64, previous *Binding) error {
	actor := ""
	if previous != nil {
		actor = previous.Actor
	}
	_, _, err := s.change(stack, name, expected, actor, func(*Binding) (*Binding, error) { return previous, nil })
	return err
}

// change edits one name of the stack at the expected revision. edit is given
// what is there, nil for nothing, and returns what is to be, nil to remove it.
func (s *Store) change(stack store.StackID, name string, expected int64, actor string, edit func(*Binding) (*Binding, error)) (previous *Binding, revision int64, err error) {
	if store.ValidateStackID(stack) != nil || !ValidName(name) {
		return nil, 0, ErrBadBinding
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.read()
	if err != nil {
		return nil, 0, err
	}
	id, err := s.identity(stack)
	if err != nil {
		return nil, 0, err
	}
	entry, err := s.current(d, stack)
	if err != nil {
		return nil, 0, err
	}
	if entry.Revision != expected {
		return nil, 0, ErrRevision
	}
	if entry.Bindings == nil {
		entry.Bindings = map[string]Binding{}
	}
	if old, ok := entry.Bindings[name]; ok {
		previous = &old
	}
	next, err := edit(previous)
	if err != nil {
		return nil, 0, err
	}
	if next == nil {
		delete(entry.Bindings, name)
	} else {
		entry.Bindings[name] = *next
		if len(entry.Bindings) > maxStackSecret {
			return nil, 0, ErrBadBinding
		}
	}
	entry.CreatedAt, entry.Revision, entry.Actor, entry.UpdatedAt = id, entry.Revision+1, actor, time.Now().UTC()
	d.Stacks[stack] = entry
	return previous, entry.Revision, s.save(d)
}

// Forget drops the bindings of a stack that was deleted, by its ID. What was
// written to targets stays on record, so that it can still be removed.
func (s *Store) Forget(stack store.StackID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.read()
	if err != nil {
		return err
	}
	if _, ok := d.Stacks[stack]; !ok {
		return nil
	}
	delete(d.Stacks, stack)
	return s.save(d)
}

// Using lists the stacks whose bindings name one connection, so a connection a
// stack's secret uses cannot be removed without naming it.
func (s *Store) Using(connection string) ([]store.StackID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.read()
	if err != nil {
		return nil, err
	}
	var out []store.StackID
	for id, entry := range d.Stacks {
		for _, b := range entry.Bindings {
			if b.Connection == connection && !b.Typed() {
				out = append(out, id)
				break
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

// Stacks lists the stacks that currently have bindings.
func (s *Store) Stacks() ([]store.StackID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.read()
	if err != nil {
		return nil, err
	}
	var out []store.StackID
	for id, entry := range d.Stacks {
		if len(entry.Bindings) > 0 {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out, nil
}

// Written lists the files Brine has recorded writing to target.
func (s *Store) Written(stack store.StackID, target string) ([]string, error) {
	_, written, err := s.work(stack, target)
	return written, err
}

// work returns the bindings to write and the names previously written to target.
func (s *Store) work(stack store.StackID, target string) (map[string]Binding, []string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.read()
	if err != nil {
		return nil, nil, err
	}
	// Bindings of a removed stack are not this operation's concern.
	var bindings map[string]Binding
	if len(d.Stacks[stack].Bindings) > 0 {
		entry, err := s.current(d, stack)
		if err != nil {
			return nil, nil, err
		}
		bindings = entry.Bindings
	}
	var written []string
	for _, r := range s.records(d, stack, target) {
		written = append(written, r.Written...)
	}
	slices.Sort(written)
	return bindings, slices.Compact(written), nil
}

// records are those of the files on target that are the stack's: its own, and
// what was left written under its name, as by a deleted stack. The host knows
// files by that name alone, so the stack's next operation would use them.
func (s *Store) records(d document, stack store.StackID, target string) (out []*targetRecord) {
	if r := d.Targets[stack][target]; r != nil {
		out = append(out, r)
	}
	if s.stacks == nil {
		return out
	}
	now, err := s.stacks.Get(stack)
	if err != nil {
		return out
	}
	for id, targets := range d.Targets {
		r := targets[target]
		// A record without a name is of a stack whose ID is its name.
		if id == stack || r == nil || len(r.Written) == 0 || cmp.Or(r.Name, string(id)) != now.Name {
			continue
		}
		// Two folders of one name on one host, as copied by hand, leave each
		// other's alone. One that is on another host left these here.
		if other, err := s.stacks.Get(id); err == nil && other.Name == now.Name && targetOf(other.Host) == target {
			continue
		}
		out = append(out, r)
	}
	return out
}

func targetOf(host string) string {
	if host == "" {
		return LocalTarget
	}
	return RemoteTarget(host)
}

// Left reports whether files that another stack wrote under this one's name are
// on target: one that was deleted, or moved away.
func (s *Store) Left(stack store.StackID, target string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.read()
	if err != nil {
		return false, err
	}
	own := d.Targets[stack][target]
	return slices.ContainsFunc(s.records(d, stack, target), func(r *targetRecord) bool { return r != own && len(r.Written) > 0 }), nil
}

func (s *Store) update(stack store.StackID, target string, change func(*targetRecord) bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.read()
	if err != nil {
		return err
	}
	if d.Targets[stack] == nil {
		d.Targets[stack] = map[string]*targetRecord{}
	}
	r := d.Targets[stack][target]
	if r == nil {
		r = &targetRecord{}
		d.Targets[stack][target] = r
	}
	if !change(r) {
		return nil
	}
	return s.save(d)
}

func (s *Store) markWritten(stack store.StackID, stackName, target, name string) error {
	return s.update(stack, target, func(r *targetRecord) bool {
		known := slices.Contains(r.Written, name)
		if known && r.Name == stackName {
			return false
		}
		if !known {
			r.Written = append(r.Written, name)
			sort.Strings(r.Written)
		}
		r.Name = stackName
		return true
	})
}

// forget drops the record of a file that is gone, or not Brine's, from every
// record the stack takes it from.
func (s *Store) forget(stack store.StackID, target, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.read()
	if err != nil {
		return err
	}
	changed := false
	for _, r := range s.records(d, stack, target) {
		if i := slices.Index(r.Written, name); i >= 0 {
			r.Written = slices.Delete(r.Written, i, i+1)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.save(d)
}

// Submitted holds the requirements of a deploy until its outcome is known.
// A nil slice (no requirements were needed) records nothing.
func (s *Store) Submitted(stack store.StackID, target, request string, required []Requirement) error {
	if required == nil {
		return nil
	}
	id, err := s.identity(stack)
	if err != nil {
		return err
	}
	return s.update(stack, target, func(r *targetRecord) bool {
		if r.CreatedAt != id {
			r.CreatedAt, r.Applied = id, nil
		}
		r.Request, r.Pending = request, required
		return true
	})
}

// Succeeded promotes the requirements of a deploy the target reported done.
func (s *Store) Succeeded(stack store.StackID, target, request string) error {
	s.mu.Lock()
	d, err := s.read()
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if r := d.Targets[stack][target]; r == nil || request == "" || r.Request != request {
		return nil
	}
	return s.update(stack, target, func(r *targetRecord) bool {
		if r.Request != request {
			return false
		}
		r.Applied, r.Request, r.Pending = r.Pending, "", nil
		return true
	})
}

// Applied returns the requirements of the last successful deploy to target.
func (s *Store) Applied(stack store.StackID, target string) ([]Requirement, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.read()
	if err != nil {
		return nil, &Error{Reason: reasonStore}
	}
	id, err := s.identity(stack)
	if err != nil {
		return nil, &Error{Reason: reasonStore}
	}
	r := d.Targets[stack][target]
	if r == nil || r.CreatedAt != id || r.Applied == nil {
		return nil, &Error{Reason: ReasonNoRecord}
	}
	return slices.Clone(r.Applied), nil
}
