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

// Before is the identities of the stacks that come before a stack: a
// foundation comes before every stack that is not one, and foundations come in
// their order; for the rest, the first group by name that holds both says which
// is first, and a group never puts a stack before a foundation.
func (s *Service) Before(stackID string) ([]string, error) {
	all, err := s.List()
	if err != nil {
		return nil, err
	}
	found, err := s.Foundations()
	if err != nil {
		return nil, err
	}
	var out []string
	if fi := slices.IndexFunc(found, func(m Member) bool { return m.Identity == stackID }); fi >= 0 {
		for _, m := range found[:fi] {
			out = append(out, m.Identity)
		}
		return out, nil
	}
	decided := map[string]bool{stackID: true}
	for _, m := range found {
		if !decided[m.Identity] {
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

// Order is stacks in the order to start them: foundations first, in their
// order, then by the order of the groups and then by name. The order is stable:
// stacks that nothing tells apart keep the order they came in.
func (s *Service) Order(stacks []store.Stack) ([]store.Stack, error) {
	all, err := s.List()
	if err != nil {
		return nil, err
	}
	found, err := s.Foundations()
	if err != nil {
		return nil, err
	}
	rank := map[string]int{}
	for i, m := range found {
		if _, ok := rank[m.Identity]; !ok && m.Identity != "" {
			rank[m.Identity] = i
		}
	}
	out := slices.Clone(stacks)
	identities := make(map[store.StackID]string, len(out))
	for _, st := range out {
		identity, _, err := s.lookup.Stack(st.ID)
		if err == nil {
			identities[st.ID] = identity
		}
	}
	slices.SortStableFunc(out, func(a, b store.Stack) int {
		ia, ib := identities[a.ID], identities[b.ID]
		ra, oka := rank[ia]
		rb, okb := rank[ib]
		switch {
		case oka && okb:
			return cmp.Compare(ra, rb)
		case oka:
			return -1
		case okb:
			return 1
		}
		for _, g := range all {
			x, y := g.index(ia), g.index(ib)
			if x >= 0 && y >= 0 && x != y {
				return cmp.Compare(x, y)
			}
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return out, nil
}
