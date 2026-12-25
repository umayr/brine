package server

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/git"
)

// Each file of the state that cannot be read is named at start; a new data
// folder and a readable one name none.
func TestUnreadableStateIsNamedAtStart(t *testing.T) {
	c := newOwnCatalog(t)
	c.make("notes")
	if bad := c.s.unreadableState(); len(bad) != 0 {
		t.Fatal("readable state was named", bad)
	}
	dir := c.s.Config.DataDir
	want := []string{
		"registry-logins.json", "git-credentials.json", git.SettingsName, "backup-destinations.json", "catalogs.json",
		"agents.json", "files.json", "managed-secrets/bindings.json", "groups.json", "config-variables/variables.json",
		"repositories/apps/repository.json", "stacks/notes/meta.json",
	}
	for _, name := range want {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("not JSON"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := c.s.unreadableState()
	for i, path := range got {
		got[i] = strings.TrimPrefix(path, dir+"/")
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("named %q\nwant  %q", got, want)
	}
}
