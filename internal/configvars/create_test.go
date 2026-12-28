package configvars

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/store"
)

func TestCreateStackIsAllOrNothing(t *testing.T) {
	s, stacks := fixture(t)
	files := map[string]string{"compose.pkl": ""}
	create := func(name string, values map[string]string) error {
		_, err := s.CreateStack(context.Background(), "", name, "compose.pkl", files, values, nil)
		return err
	}
	gone := func(name, why string) {
		t.Helper()
		if _, err := stacks.Get(store.StackID(name)); err == nil {
			t.Fatalf("%s: the stack is there", why)
		}
		raw, _ := os.ReadFile(s.dir + "/variables.json")
		if strings.Contains(string(raw), name) {
			t.Fatalf("%s: its variables are there: %s", why, raw)
		}
	}
	if err := create("bad", map[string]string{"lower": "x"}); err == nil {
		t.Fatal("a name that cannot be stored was accepted")
	}
	gone("bad", "a bad name")
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.CreateStack(cancelled, "", "cancelled", "compose.pkl", files, map[string]string{"A": "1"}, nil); err == nil {
		t.Fatal("cancelled create succeeded")
	}
	gone("cancelled", "cancelled")
	// The variables are saved before the stack is published, which a folder that
	// takes nothing new refuses.
	repo, _ := stacks.RepoDir("half")
	published := filepath.Dir(filepath.Dir(repo))
	if err := os.Chmod(published, 0o500); err != nil {
		t.Fatal(err)
	}
	if err := create("half", map[string]string{"A": "1"}); err == nil {
		t.Fatal("no error")
	}
	if err := os.Chmod(published, 0o700); err != nil {
		t.Fatal(err)
	}
	gone("half", "a failed publish")
	// A directory that takes no file fails the save.
	if err := os.Chmod(s.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	err := create("unsaved", map[string]string{"A": "1"})
	if restore := os.Chmod(s.dir, 0o700); restore != nil {
		t.Fatal(restore)
	}
	if err == nil {
		t.Fatal("no error")
	}
	gone("unsaved", "a failed save")

	if err := create("whole", map[string]string{"A": "1", "B": ""}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Effective("whole"); err != nil || !maps.Equal(got, map[string]string{"DILL_VAR_A": "1", "DILL_VAR_B": ""}) {
		t.Fatalf("%v %v", got, err)
	}
	if err := create("whole", map[string]string{"A": "2"}); err == nil {
		t.Fatal("created twice")
	}
	if got, _ := s.Values("whole"); got["A"] != "1" {
		t.Fatalf("an existing stack's variables changed: %v", got)
	}
}
