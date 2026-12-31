// Package groups keeps named, ordered lists of stacks. A stack can be in
// several. A member is a stack's name and its identity, so a stack made again
// under the name of a removed one is not in the group.
package groups

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"sync"

	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// Bounds. Members of one group are as many as a run takes.
const (
	MaxGroups = 20
	MaxStacks = 50
	maxName   = 60
	maxNote   = 300
)

var (
	ErrNotFound   = errors.New("there is no such group")
	ErrChanged    = errors.New("the group changed since this was shown")
	ErrUnreadable = errors.New("the saved groups cannot be read or written")
)

// Invalid is why a group cannot be saved, in a sentence.
type Invalid string

func (e Invalid) Error() string { return string(e) }

// Member is one stack of a group.
type Member struct {
	Stack store.StackID `json:"stack"`
	// Name is the stack's name now, filled in as the group is read.
	Name string `json:"-"`
	// At is its "host/name" now, "" for one that cannot be read.
	At string `json:"-"`
	// Identity is the stack's in triggers, webhooks.StackID.
	Identity string `json:"stack_id"`
	// Chosen says a person chose this group's update rule for the stack, where
	// more than one of its groups has one.
	Chosen bool `json:"chosen,omitempty"`
	// Unreadable says the stack is there and cannot be read.
	Unreadable bool `json:"-"`
}

// Value is what a form sends to name the member: its "host/name", or the name of
// one that cannot be read.
func (m Member) Value() string { return cmp.Or(m.At, m.Name) }

// Rule is the update rule each stack of a group has unless it has its own.
type Rule struct {
	Steps []string `json:"steps"`
	Days  []string `json:"days"`
	From  string   `json:"from"`
	Until string   `json:"until"`
	Zone  string   `json:"zone"`
	// WaitDays is nil for as in Settings.
	WaitDays *int `json:"wait_days,omitempty"`
}

// Group is a name, a note and an ordered list of stacks.
type Group struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Note    string   `json:"note,omitempty"`
	Stacks  []Member `json:"stacks"`
	Rule    *Rule    `json:"rule,omitempty"`
	Version int      `json:"version"`
	// FromFile says the settings file names the group, and Missing those of its
	// stacks that there are none of. Neither is saved.
	FromFile bool     `json:"from_file,omitempty"`
	Missing  []string `json:"-"`
}

// Has reports whether the group holds the stack.
func (g Group) Has(stackID string) bool { return g.index(stackID) >= 0 }

func (g Group) index(stackID string) int {
	return slices.IndexFunc(g.Stacks, func(m Member) bool { return m.Identity == stackID })
}

// Lookup is what groups ask of the stacks.
type Lookup interface {
	// Stack is the identity and "host/name" of the stack with an ID now. There is
	// none with "" and no error; an error is a stack that cannot be read.
	Stack(id store.StackID) (identity, at string, err error)
	// Finder gives a function that is the ID of the stack at a "host/name",
	// "" with no error without one. It reads the stacks once for all it is
	// asked, so one is used for one reading of the groups.
	Finder() func(at string) (store.StackID, error)
}

// Stacks is a Lookup over the stacks, on hosts called names.
func Stacks(stacks *store.FSStore, names hosts.Names) Lookup { return storeLookup{stacks, names} }

type storeLookup struct {
	stacks *store.FSStore
	names  hosts.Names
}

func (l storeLookup) Stack(id store.StackID) (string, string, error) {
	st, err := l.stacks.Get(id)
	switch {
	case errors.Is(err, store.ErrStackNotFound), errors.Is(err, fs.ErrNotExist):
		return "", "", nil
	case err != nil:
		return "", "", err
	}
	return webhooks.StackID(st.ID, st.CreatedAt), hosts.StackAt(l.names, st.Host, st.Name), nil
}

func (l storeLookup) Finder() func(string) (store.StackID, error) {
	find := hosts.Finder(l.stacks, l.names)
	return func(at string) (store.StackID, error) {
		st, err := find(at)
		switch {
		case errors.Is(err, store.ErrStackNotFound), errors.Is(err, fs.ErrNotExist):
			return "", nil
		case err != nil:
			return "", err
		}
		return st.ID, nil
	}
}

// Service keeps the groups in one private file.
type Service struct {
	path   string
	lookup Lookup
	mu     sync.Mutex
	// file is the groups of the settings file, and resolved the identities of
	// their members as last read.
	file     map[string][]string
	resolved map[string][]string
}

// Open keeps the groups at path. The file is read at every call, so one that
// cannot be read is reported by each and never taken for no groups.
func Open(path string, lookup Lookup) *Service { return &Service{path: path, lookup: lookup} }

// read is the file, by name, without the stacks that were deleted. Callers hold
// s.mu.
func (s *Service) read() ([]Group, error) {
	all, err := ownerfile.Read[Group](s.path)
	if err != nil {
		return nil, ErrUnreadable
	}
	type found struct {
		identity, at string
		err          error
	}
	known := map[store.StackID]found{}
	for i := range all {
		kept := []Member{}
		for _, m := range all[i].Stacks {
			now, ok := known[m.Stack]
			if !ok {
				now.identity, now.at, now.err = s.lookup.Stack(m.Stack)
				known[m.Stack] = now
			}
			m.Unreadable = now.err != nil
			// One that cannot be read has no name to show but its ID.
			_, name, _ := strings.Cut(now.at, "/")
			m.At, m.Name = now.at, cmp.Or(name, string(m.Stack))
			if m.Unreadable || now.identity == m.Identity {
				kept = append(kept, m)
			}
		}
		all[i].Stacks = kept
	}
	slices.SortFunc(all, func(a, b Group) int { return strings.Compare(a.Name, b.Name) })
	return all, nil
}

func (s *Service) write(all []Group) error {
	if ownerfile.Write(s.path, all) != nil {
		return ErrUnreadable
	}
	return nil
}

// List is every group, by name.
func (s *Service) List() ([]Group, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	saved, err := s.read()
	if err != nil {
		return nil, err
	}
	return s.withFile(saved), nil
}

// Get is one group.
func (s *Service) Get(id string) (Group, error) {
	all, err := s.List()
	if err != nil {
		return Group{}, err
	}
	for _, g := range all {
		if g.ID == id {
			return g, nil
		}
	}
	return Group{}, ErrNotFound
}

// Stacks is the names of the stacks a group holds now, in its order. One that
// cannot be read is named as well: it is still in the group.
func (s *Service) Stacks(id string) ([]string, error) {
	g, err := s.Get(id)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(g.Stacks))
	for i, m := range g.Stacks {
		names[i] = m.Name
	}
	return names, nil
}

// Identities is the identities of a group's members as saved, none for a group
// that was removed. It reads the groups' file only, so it can be asked while
// the stacks are locked.
func (s *Service) Identities(id string) ([]string, error) {
	s.mu.Lock()
	ids, ok := s.resolved[id]
	s.mu.Unlock()
	if ok {
		return ids, nil
	}
	all, err := ownerfile.Read[Group](s.path)
	if err != nil {
		return nil, ErrUnreadable
	}
	var out []string
	for _, g := range all {
		if g.ID == id {
			for _, m := range g.Stacks {
				out = append(out, m.Identity)
			}
		}
	}
	return out, nil
}

// Before is the identities of the stacks that come before a stack: for each
// other one, the first group by name that holds both says which is first.
func (s *Service) Before(stackID string) ([]string, error) {
	all, err := s.List()
	if err != nil {
		return nil, err
	}
	var out []string
	decided := map[string]bool{stackID: true}
	for _, g := range all {
		own := g.index(stackID)
		if own < 0 {
			continue
		}
		for i, m := range g.Stacks {
			if !decided[m.Identity] {
				decided[m.Identity] = true
				if i < own {
					out = append(out, m.Identity)
				}
			}
		}
	}
	return out, nil
}

// RuleFor is the group whose update rule a stack has where it has none of its
// own, or nil. Where several of its groups have one and none is chosen, it has
// none, and they are all returned as choices.
func RuleFor(all []Group, stackID string) (from *Group, choices []Group) {
	for _, g := range all {
		i := g.index(stackID)
		if i < 0 || g.Rule == nil {
			continue
		}
		if g.Stacks[i].Chosen {
			from = &g
		}
		choices = append(choices, g)
	}
	switch len(choices) {
	case 0:
		return nil, nil
	case 1:
		return &choices[0], nil
	}
	return from, choices
}

// Save adds a group, or changes the one with in.ID if it is still in.Version.
// Members keep the choice made for them.
func (s *Service) Save(in Group) (Group, error) {
	in.Name, in.Note = strings.TrimSpace(in.Name), strings.TrimSpace(strings.ReplaceAll(in.Note, "\r\n", "\n"))
	control := func(r rune) bool { return r < ' ' && r != '\n' || r == 0x7f }
	switch {
	case in.Name == "" || len(in.Name) > maxName || strings.ContainsFunc(in.Name, control) || strings.Contains(in.Name, "\n"):
		return in, Invalid("Give the group a name of up to 60 characters")
	case len(in.Note) > maxNote || strings.ContainsFunc(in.Note, control):
		return in, Invalid("A note has up to 300 characters")
	case len(in.Stacks) > MaxStacks:
		return in, Invalid("A group holds at most 50 stacks")
	}
	for i, m := range in.Stacks {
		if slices.ContainsFunc(in.Stacks[:i], func(o Member) bool { return o.Stack == m.Stack }) {
			return in, Invalid("List each stack once")
		}
	}
	if in.Stacks == nil {
		in.Stacks = []Member{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.read()
	if err != nil {
		return in, err
	}
	if _, ok := s.file[in.Name]; ok || s.fromFile(all, in.ID) {
		return in, settingsfile.ErrSet
	}
	if slices.ContainsFunc(all, func(g Group) bool { return g.ID != in.ID && g.Name == in.Name }) {
		return in, Invalid("Another group has this name")
	}
	if in.ID == "" {
		if len(all) >= MaxGroups {
			return in, Invalid("Brine keeps at most 20 groups")
		}
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			return in, err
		}
		in.ID, in.Version = "grp_"+hex.EncodeToString(b), 1
		all = append(all, in)
	} else {
		i := slices.IndexFunc(all, func(g Group) bool { return g.ID == in.ID })
		switch {
		case i < 0:
			return in, ErrNotFound
		case all[i].Version != in.Version:
			return in, ErrChanged
		}
		in.Stacks = slices.Clone(in.Stacks)
		for j, m := range in.Stacks {
			if at := all[i].index(m.Identity); at >= 0 {
				in.Stacks[j].Chosen = all[i].Stacks[at].Chosen
			}
		}
		in.Version++
		all[i] = in
	}
	return in, s.write(all)
}

// Delete removes a group. No stack is touched.
func (s *Service) Delete(id string, version int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.read()
	if err != nil {
		return err
	}
	if s.fromFile(all, id) {
		return settingsfile.ErrSet
	}
	i := slices.IndexFunc(all, func(g Group) bool { return g.ID == id })
	switch {
	case i < 0:
		return ErrNotFound
	case all[i].Version != version:
		return ErrChanged
	}
	return s.write(slices.Delete(all, i, i+1))
}

// Choose takes the update rule of one of a stack's groups for it.
func (s *Service) Choose(stackID, groupID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.read()
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(all, func(g Group) bool { return g.ID == groupID && g.Rule != nil && g.Has(stackID) }) {
		return ErrNotFound
	}
	for _, g := range all {
		if i := g.index(stackID); i >= 0 {
			g.Stacks[i].Chosen = g.ID == groupID
		}
	}
	return s.write(all)
}
