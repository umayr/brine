package secretfiles

import (
	"slices"
	"testing"

	"github.com/umayr/brine/internal/store"
)

// A file is recorded with the name it was written under, and a stack of that
// name takes over what a stack that is gone left there.
func TestFilesAreFoundByTheNameTheyWereWrittenUnder(t *testing.T) {
	dir := t.TempDir()
	stacks, err := store.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	web, err := stacks.Create("web", "// web\n")
	if err != nil {
		t.Fatal(err)
	}
	api, err := stacks.Create("api", "// api\n")
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(dir, stacks)
	for _, left := range []struct {
		id         store.StackID
		name, file string
	}{
		{"web", "", "before-names"}, // of a stack whose ID was its name
		{"_gone", "web", "after"},
		{"_other", "api", "of-another-name"},
	} {
		if err := s.markWritten(left.id, left.name, LocalTarget, left.file); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Written(web.ID, LocalTarget)
	if err != nil || !slices.Equal(got, []string{"after", "before-names"}) {
		t.Fatal(got, err)
	}
	if got, err := s.Written(web.ID, RemoteTarget("h1")); err != nil || len(got) != 0 {
		t.Fatal("files of another host", got, err)
	}
	if err := s.forget(web.ID, LocalTarget, "after"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Written(web.ID, LocalTarget); err != nil || !slices.Equal(got, []string{"before-names"}) {
		t.Fatal(got, err)
	}
	if got, err := s.Written(api.ID, LocalTarget); err != nil || !slices.Equal(got, []string{"of-another-name"}) {
		t.Fatal(got, err)
	}
	if err := s.markWritten(web.ID, "web", LocalTarget, "own"); err != nil {
		t.Fatal(err)
	}
	if d, err := s.read(); err != nil || d.Targets[web.ID][LocalTarget].Name != "web" {
		t.Fatal("the name is not recorded", err)
	}
}
