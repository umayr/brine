package groups

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
)

// Fix has the groups of the settings file, each the stacks of its name in order,
// read in place of the saved ones of those names, which stay as they are. Call
// it before anything reads the groups.
func (s *Service) Fix(file map[string][]string) {
	s.mu.Lock()
	s.file, s.resolved = file, map[string][]string{}
	s.mu.Unlock()
	_, _ = s.List() // resolves the names for Identities
}

// FixFoundations makes the foundations of the settings file those given, in
// order. An empty listing leaves the saved ones as they are.
func (s *Service) FixFoundations(at []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(at) == 0 {
		s.fileFoundations = nil
		return
	}
	s.fileFoundations = slices.Clone(at)
}

// CheckFile refuses a group of the settings file as Save would, and a member
// that does not say a stack's host and name.
func CheckFile(name string, stacks []string) error {
	switch {
	case strings.TrimSpace(name) != name || strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || r == 0x7f }):
		return Invalid("A name is one line, without spaces around it")
	case len(stacks) > MaxStacks:
		return Invalid("A group holds at most 50 stacks")
	case len(slices.Compact(slices.Sorted(slices.Values(stacks)))) != len(stacks):
		return Invalid("List each stack once")
	}
	for _, member := range stacks {
		if err := checkAt(member); err != nil {
			return err
		}
	}
	return nil
}

// CheckFoundations refuses the foundations of the settings file as Save would.
func CheckFoundations(stacks []string) error {
	switch {
	case len(stacks) > MaxFoundations:
		return Invalid("Brine keeps at most 20 foundations")
	case len(slices.Compact(slices.Sorted(slices.Values(stacks)))) != len(stacks):
		return Invalid("List each stack once")
	}
	for _, member := range stacks {
		if err := checkAt(member); err != nil {
			return err
		}
	}
	return nil
}

// checkAt refuses a member that does not say a stack's host and name.
func checkAt(member string) error {
	host, name, ok := strings.Cut(member, "/")
	if !ok || !hosts.ValidName(host) && !store.ValidHostID(host) || store.ValidateStackName(name) != nil {
		return Invalid(fmt.Sprintf(`%q is not a stack's host and name, such as "nas/web"`, member))
	}
	return nil
}

// withFile is saved with the settings file's groups in place of those of their
// names. One of the file has the saved one's ID, so that what names it still
// does, and its note and update rule, which the file cannot name. Callers hold
// s.mu.
func (s *Service) withFile(saved []Group) []Group {
	if len(s.file) == 0 {
		return saved
	}
	out := slices.DeleteFunc(slices.Clone(saved), func(g Group) bool { _, ok := s.file[g.Name]; return ok })
	find := s.lookup.Finder()
	for name, stacks := range s.file {
		sum := sha256.Sum256([]byte(name))
		g := Group{ID: "grp_" + hex.EncodeToString(sum[:16]), Name: name, Stacks: []Member{}, FromFile: true}
		var was Group
		if i := slices.IndexFunc(saved, func(g Group) bool { return g.Name == name }); i >= 0 {
			was = saved[i]
			g.ID, g.Note, g.Rule, g.Version = was.ID, was.Note, was.Rule, was.Version
		}
		ids := []string{}
		for _, stack := range stacks {
			id, err := find(stack)
			var identity string
			if err == nil && id != "" {
				identity, _, err = s.lookup.Stack(id)
			}
			if identity == "" && err == nil {
				g.Missing = append(g.Missing, stack)
				continue
			}
			chosen := slices.ContainsFunc(was.Stacks, func(m Member) bool { return m.At == stack && m.Chosen })
			_, name, _ := strings.Cut(stack, "/")
			g.Stacks = append(g.Stacks, Member{Stack: id, Name: name, At: stack, Identity: identity, Chosen: chosen, Unreadable: err != nil})
			if identity != "" {
				ids = append(ids, identity)
			}
		}
		s.resolved[g.ID] = ids
		out = append(out, g)
	}
	slices.SortFunc(out, func(a, b Group) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// fromFile says that id is of a group of the settings file. Callers hold s.mu.
func (s *Service) fromFile(saved []Group, id string) bool {
	return id != "" && slices.ContainsFunc(s.withFile(saved), func(g Group) bool { return g.FromFile && g.ID == id })
}
