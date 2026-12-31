package groups

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/umayr/brine/internal/store"
)

// stacks is the identity of each stack there is; "?" is one that cannot be read.
type stacks map[string]string

func (s stacks) Stack(id store.StackID) (string, string, error) {
	if s[string(id)] == "?" {
		return "", "", errors.New("unreadable")
	}
	return s[string(id)], string(id), nil
}

func (s stacks) Finder() func(string) (store.StackID, error) {
	return func(name string) (store.StackID, error) { return store.StackID(name), nil }
}

func members(names ...string) []Member {
	var out []Member
	for _, n := range names {
		out = append(out, Member{Stack: store.StackID(n), Identity: n + "1"})
	}
	return out
}

func setup(t *testing.T) (*Service, stacks) {
	have := stacks{"db": "db1", "app": "app1", "web": "web1"}
	return Open(filepath.Join(t.TempDir(), "groups.json"), have), have
}

func save(t *testing.T, s *Service, g Group) Group {
	t.Helper()
	g, err := s.Save(g)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestAStackRemovedAndMadeAgainIsNotInItsGroups(t *testing.T) {
	s, have := setup(t)
	g := save(t, s, Group{Name: "media", Stacks: members("db", "app", "web")})
	have["app"], have["web"] = "app2", "?"
	delete(have, "db")
	got, err := s.Get(g.ID)
	if err != nil || len(got.Stacks) != 1 || got.Stacks[0].Stack != "web" || !got.Stacks[0].Unreadable {
		t.Fatalf("%+v %v", got.Stacks, err)
	}
	if names, err := s.Stacks(g.ID); err != nil || !slices.Equal(names, []string{"web"}) {
		t.Fatal(names, err)
	}
}

func TestSaveRefusesAStaleAndABadGroup(t *testing.T) {
	s, _ := setup(t)
	g := save(t, s, Group{Name: "media", Stacks: members("db")})
	save(t, s, g)
	if _, err := s.Save(g); !errors.Is(err, ErrChanged) {
		t.Error("stale:", err)
	}
	if err := s.Delete(g.ID, g.Version); !errors.Is(err, ErrChanged) {
		t.Error("stale delete:", err)
	}
	var invalid Invalid
	for _, bad := range []Group{{Name: " "}, {Name: "media"}, {Name: "x", Stacks: members("db", "db")}, {Name: "a\nb"}} {
		if _, err := s.Save(bad); !errors.As(err, &invalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}

func TestAnUnreadableFileIsNeverNoGroups(t *testing.T) {
	s, _ := setup(t)
	g := save(t, s, Group{Name: "media", Stacks: members("db")})
	if err := os.WriteFile(s.path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.List(); !errors.Is(err, ErrUnreadable) {
		t.Error(err)
	}
	if _, err := s.Identities(g.ID); !errors.Is(err, ErrUnreadable) {
		t.Error(err)
	}
	if _, err := s.Save(Group{Name: "other"}); !errors.Is(err, ErrUnreadable) {
		t.Error("saved over it:", err)
	}
}

func TestTheFirstGroupByNameGivesTheOrder(t *testing.T) {
	s, _ := setup(t)
	save(t, s, Group{Name: "b", Stacks: members("app", "db", "web")})
	save(t, s, Group{Name: "a", Stacks: members("db", "app")})
	for id, want := range map[string][]string{"db1": nil, "app1": {"db1"}, "web1": {"app1", "db1"}} {
		got, err := s.Before(id)
		slices.Sort(got)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("before %s: %v %v", id, got, err)
		}
	}
}

func TestTwoRulesGiveNoneUntilOneIsChosen(t *testing.T) {
	s, _ := setup(t)
	a := save(t, s, Group{Name: "a", Stacks: members("db"), Rule: &Rule{}})
	save(t, s, Group{Name: "b", Stacks: members("db")})
	rule := func() (string, int) {
		all, err := s.List()
		if err != nil {
			t.Fatal(err)
		}
		from, choices := RuleFor(all, "db1")
		if from == nil {
			return "", len(choices)
		}
		return from.Name, len(choices)
	}
	if from, n := rule(); from != "a" || n != 0 {
		t.Fatal(from, n)
	}
	c := save(t, s, Group{Name: "c", Stacks: members("db"), Rule: &Rule{}})
	if from, n := rule(); from != "" || n != 2 {
		t.Fatal(from, n)
	}
	if err := s.Choose("db1", c.ID); err != nil {
		t.Fatal(err)
	}
	if from, _ := rule(); from != "c" {
		t.Fatal(from)
	}
	// Saving the group keeps the choice.
	all, _ := s.List()
	save(t, s, all[2])
	if from, _ := rule(); from != "c" {
		t.Fatal(from)
	}
	if err := s.Choose("web1", a.ID); !errors.Is(err, ErrNotFound) {
		t.Error("a stack that is not in the group:", err)
	}
}
