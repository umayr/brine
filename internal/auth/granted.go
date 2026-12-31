package auth

import (
	"slices"

	"github.com/umayr/brine/internal/store"
)

// A group's line follows the group at each request, but a log followed or output
// being read goes on after its request. So the stacks each group has given are
// kept, and once one is out of its group, what those with a line for the group
// have open is ended, as a change of their lines ends it.

// grant is a stack that a group gave a request.
type grant struct {
	id   store.StackID
	made int64
}

func grantOf(s BoundStack) grant { return grant{s.ID, s.Made.UnixNano()} }

// noteGranted keeps what groups gave. a.mu must not be held.
func (a *Authenticator) noteGranted(given map[string][]BoundStack) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, stacks := range given {
		if a.granted == nil {
			a.granted = map[string]map[grant]bool{}
		}
		if a.granted[id] == nil {
			a.granted[id] = map[grant]bool{}
		}
		for _, s := range stacks {
			a.granted[id][grantOf(s)] = true
		}
	}
}

// GroupsChanged ends what people with a line for a group have open once the
// group no longer holds a stack that it gave them, or cannot be read. A stack
// added to a group ends nothing. It is called when a group is saved or removed,
// and now and then for what else takes a stack out of one: a new name of its
// host, or a move of a group of the settings file.
func (a *Authenticator) GroupsChanged() {
	a.mu.Lock()
	idle := len(a.granted) == 0 || a.groups == nil
	a.mu.Unlock()
	if idle {
		return
	}
	groups, err := a.groups()
	if err != nil {
		groups = nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	lost := map[string]bool{}
	for id, given := range a.granted {
		now := map[grant]bool{}
		for _, s := range groups[id].Stacks {
			now[grantOf(s)] = true
		}
		for g := range given {
			if !now[g] {
				delete(given, g)
				lost[id] = true
			}
		}
		if len(given) == 0 {
			delete(a.granted, id)
		}
	}
	if len(lost) == 0 || a.people == nil {
		return
	}
	for _, p := range a.people.People {
		if slices.ContainsFunc(p.Lines, func(l Line) bool { return lost[l.Group] }) {
			a.endPersonLocked(p.Handle)
		}
	}
}
