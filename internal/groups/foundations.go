package groups

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/store"
)

// MaxFoundations is how many foundation stacks Brine keeps.
const MaxFoundations = 20

// foundationsPath is where the saved foundations are, beside the groups.
func (s *Service) foundationsPath() string {
	return filepath.Join(filepath.Dir(s.path), "foundations.json")
}

// readFoundations is the foundations in order, without the stacks that were
// deleted. Callers hold s.mu.
func (s *Service) readFoundations() ([]Member, error) {
	if len(s.fileFoundations) > 0 {
		find := s.lookup.Finder()
		out := []Member{}
		for _, at := range s.fileFoundations {
			_, name, _ := strings.Cut(at, "/")
			id, err := find(at)
			if err != nil {
				out = append(out, Member{Name: cmp.Or(name, at), At: at, Unreadable: true})
				continue
			}
			if id == "" {
				continue
			}
			identity, now, err := s.lookup.Stack(id)
			if err != nil {
				out = append(out, Member{Stack: id, Name: cmp.Or(name, at), At: at, Unreadable: true})
				continue
			}
			if identity == "" {
				continue
			}
			_, current, _ := strings.Cut(now, "/")
			out = append(out, Member{Stack: id, Identity: identity, Name: cmp.Or(current, name), At: cmp.Or(now, at)})
		}
		return out, nil
	}
	saved, err := ownerfile.Read[Member](s.foundationsPath())
	if err != nil {
		return nil, ErrUnreadable
	}
	out := []Member{}
	for _, m := range saved {
		identity, at, err := s.lookup.Stack(m.Stack)
		if err != nil {
			m.Unreadable, m.At, m.Name = true, "", string(m.Stack)
			out = append(out, m)
			continue
		}
		if identity == "" || identity != m.Identity {
			continue
		}
		_, name, _ := strings.Cut(at, "/")
		m.At, m.Name = at, cmp.Or(name, string(m.Stack))
		out = append(out, m)
	}
	return out, nil
}

// Foundations is the foundation stacks in their order, as "host/name" and with
// the identities of their members.
func (s *Service) Foundations() ([]Member, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readFoundations()
}

// FoundationIdentities is the identities of the foundations, in order.
func (s *Service) FoundationIdentities() ([]string, error) {
	all, err := s.Foundations()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(all))
	for _, m := range all {
		if m.Identity != "" {
			out = append(out, m.Identity)
		}
	}
	return out, nil
}

// FoundationsFromFile says whether the settings file names the foundations.
func (s *Service) FoundationsFromFile() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.fileFoundations) > 0
}

// SaveFoundations replaces the foundations with members, in order. A stack that
// is gone is left out and one of the settings file is refused.
func (s *Service) SaveFoundations(members []Member) error {
	if len(members) > MaxFoundations {
		return Invalid("Brine keeps at most 20 foundations")
	}
	for i, m := range members {
		if slices.ContainsFunc(members[:i], func(o Member) bool {
			return o.Stack == m.Stack || m.Identity != "" && o.Identity == m.Identity
		}) {
			return Invalid("List each stack once")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.fileFoundations) > 0 {
		return settingsfile.ErrSet
	}
	kept := make([]Member, 0, len(members))
	for _, m := range members {
		identity, at, err := s.lookup.Stack(m.Stack)
		switch {
		case err != nil:
			kept = append(kept, m)
		case identity == "", m.Identity != "" && identity != m.Identity:
			// Gone, or made again under the same ID.
		default:
			m.Identity, m.Unreadable = identity, false
			_, name, _ := strings.Cut(at, "/")
			m.At, m.Name = at, cmp.Or(name, string(m.Stack))
			kept = append(kept, m)
		}
	}
	if ownerfile.Write(s.foundationsPath(), kept) != nil {
		return ErrUnreadable
	}
	return nil
}

// beforeOf is Before over groups and foundations already read.
func beforeOf(stackID string, all []Group, found []Member) []string {
	if stackID == "" {
		return nil
	}
	var out []string
	if fi := slices.IndexFunc(found, func(m Member) bool { return m.Identity == stackID }); fi >= 0 {
		for _, m := range found[:fi] {
			if m.Identity != "" {
				out = append(out, m.Identity)
			}
		}
		return out
	}
	decided := map[string]bool{stackID: true}
	for _, m := range found {
		if m.Identity != "" && !decided[m.Identity] {
			decided[m.Identity] = true
			out = append(out, m.Identity)
		}
	}
	for _, g := range all {
		own := g.index(stackID)
		if own < 0 {
			continue
		}
		for i, m := range g.Stacks {
			if m.Identity == "" || decided[m.Identity] {
				continue
			}
			decided[m.Identity] = true
			if i < own {
				out = append(out, m.Identity)
			}
		}
	}
	return out
}

// Before is the identities of the stacks that come before a stack: a
// foundation comes before every stack that is not one, and foundations come in
// their order; for the rest, the first group by name that holds both says which
// is first, and a group never puts a stack before a foundation. A member
// without an identity is left out.
func (s *Service) Before(stackID string) ([]string, error) {
	all, err := s.List()
	if err != nil {
		return nil, err
	}
	found, err := s.Foundations()
	if err != nil {
		return nil, err
	}
	return beforeOf(stackID, all, found), nil
}

// Order is stacks in the order to start them: foundations first, in their
// order, then by the groups and then by name. It takes the first stack by name
// whose stacks before it, among those given, are already taken; where groups
// contradict each other and none is left, it takes the first by name. The order
// is stable.
func (s *Service) Order(stacks []store.Stack) ([]store.Stack, error) {
	all, err := s.List()
	if err != nil {
		return nil, err
	}
	found, err := s.Foundations()
	if err != nil {
		return nil, err
	}
	out := slices.Clone(stacks)
	slices.SortStableFunc(out, func(a, b store.Stack) int { return cmp.Compare(a.Name, b.Name) })
	ids := make([]string, len(out))
	need := make([][]string, len(out))
	given := map[string]bool{}
	for i, st := range out {
		if identity, _, err := s.lookup.Stack(st.ID); err == nil && identity != "" {
			ids[i], given[identity] = identity, true
			need[i] = beforeOf(identity, all, found)
		}
	}
	taken := map[string]bool{}
	used := make([]bool, len(out))
	result := make([]store.Stack, 0, len(out))
	for len(result) < len(out) {
		pick := -1
		for i := range out {
			if used[i] {
				continue
			}
			if pick < 0 {
				pick = i
			}
			ready := true
			for _, before := range need[i] {
				if given[before] && !taken[before] {
					ready = false
					break
				}
			}
			if ready {
				pick = i
				break
			}
		}
		used[pick] = true
		if ids[pick] != "" {
			taken[ids[pick]] = true
		}
		result = append(result, out[pick])
	}
	return result, nil
}
