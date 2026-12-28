package store

import (
	"errors"
	"testing"
)

func TestANameIsTakenOnItsHostOnly(t *testing.T) {
	t.Parallel()
	s, err := NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	create := func(host string) (*Stack, error) {
		return s.CreateFiles(host, "dns", "compose.pkl", map[string]string{"compose.pkl": "x"})
	}
	here, err := create("")
	if err != nil {
		t.Fatal(err)
	}
	there, err := create("h1")
	if err != nil {
		t.Fatal("another host:", err)
	}
	var exists *ExistsError
	for _, host := range []string{"", "h1"} {
		if _, err := create(host); !errors.As(err, &exists) {
			t.Errorf("a second on %q: %v", host, err)
		}
	}
	if err := s.SetHost(here.ID, "h1"); !errors.As(err, &exists) {
		t.Error("moved onto its namesake:", err)
	}
	if err := s.SetHost(there.ID, ""); !errors.As(err, &exists) {
		t.Error("moved onto its namesake:", err)
	}
	for host, id := range map[string]StackID{"": here.ID, "h1": there.ID} {
		if st, err := s.Find(host, "dns"); err != nil || st.ID != id {
			t.Errorf("Find %q: %v %v", host, st, err)
		}
	}
	if broken, err := s.Unreadable(); err != nil || len(broken) != 0 {
		t.Errorf("unreadable: %v %v", broken, err)
	}
}
