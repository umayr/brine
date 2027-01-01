package groups

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/settingsfile"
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

func TestFoundationsAreSavedInOrderAndGoneStacksAreDropped(t *testing.T) {
	s, have := setup(t)
	found := members("db", "web")
	if err := s.SaveFoundations(found); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveFoundations(members("db", "db")); !errors.As(err, new(Invalid)) {
		t.Errorf("duplicate: %v", err)
	}
	if err := s.SaveFoundations(nil); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveFoundations(found); err != nil {
		t.Fatal(err)
	}
	got, err := s.Foundations()
	if err != nil || len(got) != 2 || got[0].Identity != "db1" || got[1].Identity != "web1" || got[0].At != "db" {
		t.Fatalf("foundations %+v %v", got, err)
	}
	// A stack that is gone is left out, and its saved entry goes at the next save.
	delete(have, "db")
	got, err = s.Foundations()
	if err != nil || len(got) != 1 || got[0].Identity != "web1" {
		t.Fatalf("after delete %+v %v", got, err)
	}
	if err := s.SaveFoundations([]Member{{Stack: "web", Identity: "web1"}, {Stack: "db", Identity: "db1"}}); err != nil {
		t.Fatal(err)
	}
	saved, err := ownerfile.Read[Member](s.foundationsPath())
	if err != nil || len(saved) != 1 || saved[0].Stack != "web" {
		t.Fatalf("saved %+v %v", saved, err)
	}
	// Everything over the limit is refused.
	many := make([]Member, MaxFoundations+1)
	for i := range many {
		many[i].Stack = store.StackID(string(rune('a' + i)))
		many[i].Identity = string(rune('a' + i))
	}
	if err := s.SaveFoundations(many); !errors.As(err, new(Invalid)) {
		t.Errorf("too many: %v", err)
	}
}

func TestFoundationsFollowTheSettingsFileAndARefusedSaveLeavesThem(t *testing.T) {
	s, _ := setup(t)
	if err := s.SaveFoundations(members("db")); err != nil {
		t.Fatal(err)
	}
	s.FixFoundations([]string{"web", "gone"})
	if !s.FoundationsFromFile() {
		t.Fatal("not from file")
	}
	got, err := s.Foundations()
	if err != nil || len(got) != 1 || got[0].Identity != "web1" {
		t.Fatalf("from file %+v %v", got, err)
	}
	if err := s.SaveFoundations(members("app")); !errors.Is(err, settingsfile.ErrSet) {
		t.Fatalf("saved over file: %v", err)
	}
	s.FixFoundations(nil)
	if err := s.SaveFoundations(members("app")); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Foundations(); err != nil || len(got) != 1 || got[0].Identity != "app1" {
		t.Fatalf("after file: %+v %v", got, err)
	}
	for _, bad := range [][]string{{"local/a", "local/a"}, {"nowhere"}, {"local/a", "local/b", "local/c", "local/d", "local/e", "local/f", "local/g", "local/h", "local/i", "local/j", "local/k", "local/l", "local/m", "local/n", "local/o", "local/p", "local/q", "local/r", "local/s", "local/t", "local/u"}} {
		if err := CheckFoundations(bad); !errors.As(err, new(Invalid)) {
			t.Errorf("%v: %v", bad, err)
		}
	}
	if err := CheckFoundations([]string{"nas/dns", "nas/auth"}); err != nil {
		t.Fatal(err)
	}
}

func TestBeforePutsFoundationsBeforeTheGroups(t *testing.T) {
	s, _ := setup(t)
	if err := s.SaveFoundations(members("db", "web")); err != nil {
		t.Fatal(err)
	}
	save(t, s, Group{Name: "a", Stacks: members("app", "db", "web")})
	for id, want := range map[string][]string{
		"db1":  nil,
		"web1": {"db1"},
		"app1": {"db1", "web1"},
	} {
		got, err := s.Before(id)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("before %s: %v %v, want %v", id, got, err, want)
		}
	}
}

func TestOrderIsStableWhenNamesAndGroupsGoInACircle(t *testing.T) {
	have := stacks{"x": "x1", "y": "y1", "z": "z1"}
	s := Open(filepath.Join(t.TempDir(), "groups.json"), have)
	save(t, s, Group{Name: "g", Stacks: members("x", "y")}) // x before y; names y "a", z "b", x "c"
	got, err := s.Order([]store.Stack{{ID: "x", Name: "c"}, {ID: "y", Name: "a"}, {ID: "z", Name: "b"}})
	if err != nil {
		t.Fatal(err)
	}
	var ids []store.StackID
	for _, st := range got {
		ids = append(ids, st.ID)
	}
	// y waits for x, x by name after z, so z, x, y.
	if want := []store.StackID{"z", "x", "y"}; !slices.Equal(ids, want) {
		t.Fatalf("order %v, want %v", ids, want)
	}
}

func TestOrderTakesTheFirstNameWhenGroupsContradictEachOther(t *testing.T) {
	have := stacks{"a": "a1", "b": "b1", "c": "c1"}
	s := Open(filepath.Join(t.TempDir(), "groups.json"), have)
	save(t, s, Group{Name: "g1", Stacks: members("a", "b")})
	save(t, s, Group{Name: "g2", Stacks: members("b", "c")})
	save(t, s, Group{Name: "g3", Stacks: members("c", "a")})
	got, err := s.Order([]store.Stack{{ID: "a", Name: "a"}, {ID: "b", Name: "b"}, {ID: "c", Name: "c"}})
	if err != nil {
		t.Fatal(err)
	}
	var ids []store.StackID
	for _, st := range got {
		ids = append(ids, st.ID)
	}
	if want := []store.StackID{"a", "b", "c"}; !slices.Equal(ids, want) {
		t.Fatalf("order %v, want %v", ids, want)
	}
}

func TestMembersWithoutAnIdentityAreLeftOut(t *testing.T) {
	have := stacks{"db": "db1", "web": "web1", "bad": "?"}
	s := Open(filepath.Join(t.TempDir(), "groups.json"), have)
	s.Fix(map[string][]string{"g": {"bad", "db", "web"}})
	s.FixFoundations([]string{"bad"})
	all, err := s.List()
	if err != nil || len(all) != 1 {
		t.Fatal(all, err)
	}
	if ids, err := s.Identities(all[0].ID); err != nil || !slices.Equal(ids, []string{"db1", "web1"}) {
		t.Fatalf("identities %v %v", ids, err)
	}
	if ids, err := s.FoundationIdentities(); err != nil || len(ids) != 0 {
		t.Fatalf("foundation identities %v %v", ids, err)
	}
	if got, err := s.Before("web1"); err != nil || !slices.Equal(got, []string{"db1"}) {
		t.Fatalf("before web1 %v %v", got, err)
	}
	if got, err := s.Before("db1"); err != nil || len(got) != 0 {
		t.Fatalf("before db1 %v %v", got, err)
	}
}

func TestOrderStartsFoundationsThenGroupsThenNames(t *testing.T) {
	have := stacks{"dns": "dns1", "auth": "auth1", "db": "db1", "app": "app1", "web": "web1", "alpha": "alpha1", "zeta": "zeta1"}
	s := Open(filepath.Join(t.TempDir(), "groups.json"), have)
	if err := s.SaveFoundations([]Member{{Stack: "dns", Identity: "dns1"}, {Stack: "auth", Identity: "auth1"}}); err != nil {
		t.Fatal(err)
	}
	save(t, s, Group{Name: "a", Stacks: members("app", "db")})
	in := []store.Stack{{ID: "zeta", Name: "zeta"}, {ID: "web", Name: "web"}, {ID: "app", Name: "app"},
		{ID: "alpha", Name: "alpha"}, {ID: "auth", Name: "auth"}, {ID: "db", Name: "db"}, {ID: "dns", Name: "dns"}}
	got, err := s.Order(in)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, st := range got {
		names = append(names, st.Name)
	}
	// Foundations in their order; app before db by their group; the rest by name.
	if want := []string{"dns", "auth", "alpha", "app", "db", "web", "zeta"}; !slices.Equal(names, want) {
		t.Fatalf("order %v, want %v", names, want)
	}
	if err := os.WriteFile(s.path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Order(in); !errors.Is(err, ErrUnreadable) {
		t.Errorf("order of unreadable groups: %v", err)
	}
}
