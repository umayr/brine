package repos

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	gitpkg "github.com/umayr/brine/internal/git"
)

// A submodule that cannot be fetched holds back the stack whose folder has it,
// and no other, and says which one it is and why.
func TestSubmoduleThatFailsHoldsBackItsStack(t *testing.T) {
	r := newRig(t, map[string]string{"web/compose.pkl": recipe, "db/compose.pkl": recipe})
	ctx := context.Background()
	id := r.connect().ID
	for _, name := range []string{"web", "db"} {
		if _, err := r.s.Add(ctx, id, name, name, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	link := func(text string) {
		t.Helper()
		if err := os.Mkdir(filepath.Join(r.origin, "web/lib"), 0o700); err != nil {
			t.Fatal(err)
		}
		r.git("update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("1", 40)+",web/lib")
		r.commit(map[string]string{
			".gitmodules":     "[submodule \"lib\"]\n\tpath = web/lib\n\turl = file:///synthetic\n",
			"web/compose.pkl": recipe + text, "db/compose.pkl": recipe + text,
		})
	}
	unlink := func(text string) {
		t.Helper()
		r.git("rm", "-q", "--cached", "web/lib")
		r.commit(map[string]string{".gitmodules": "", "web/lib": "", "web/compose.pkl": recipe + text})
	}
	names := func(why string) bool { return strings.Contains(why, "web/lib") && strings.Contains(why, "https") }
	on := PlaceChange{Submodules: new(true)}

	// While they are not fetched, a stack without one of them goes on.
	link("// one\n")
	if moved := r.sync(id); !slices.Contains(moved, "db") {
		t.Fatal(moved)
	}
	// Turning it on is refused as a whole for the one that fails.
	var busy *BusyError
	if _, err := r.s.ReviewPlace(ctx, id, on); !errors.As(err, &busy) || busy.Stack != "web" || !names(busy.Why) {
		t.Fatal(err)
	}

	unlink("")
	if err := r.s.ChangePlace(ctx, id, on, r.placeToken(id, on), "owner"); err != nil {
		t.Fatal(err)
	}
	link("// two\n")
	if moved, err := r.s.Sync(ctx, id); err != nil || !slices.Equal(ids(moved), []string{"db"}) {
		t.Fatal(moved, err)
	}
	web, err := r.stacks.Get("web")
	if err != nil || !names(web.Git.SyncError) || r.read("web", "compose.pkl") != recipe {
		t.Fatal(web.Git, err)
	}
	if db, err := r.stacks.Get("db"); err != nil || db.Git.SyncError != "" {
		t.Fatal(db.Git, err)
	}
	if list, err := r.s.Submodules(id); err != nil || len(list) != 1 || !strings.Contains(list[0].Error, "https") {
		t.Fatal(list, err)
	}

	unlink("// without\n")
	if moved := r.sync(id); !slices.Equal(moved, []string{"web"}) {
		t.Fatal(moved)
	}
	if web, err := r.stacks.Get("web"); err != nil || web.Git.SyncError != "" {
		t.Fatal(web.Git, err)
	}
}

// What a new repository takes from the settings, and what it does not.
func TestConnectTakesTheDefaults(t *testing.T) {
	r := newRig(t, map[string]string{"web/compose.pkl": recipe})
	runner := gitpkg.New()
	runner.Settings = gitpkg.OpenSettings(r.data)
	r.s = New(r.data, r.stacks, runner, nil, r.s.lock)
	if err := runner.Settings.Save(gitpkg.Settings{PollInterval: "12m", Submodules: true}); err != nil {
		t.Fatal(err)
	}
	repo := r.connect()
	if !repo.Submodules || repo.PollInterval != "12m" {
		t.Fatal(repo)
	}
	repo, err := r.s.Connect(context.Background(), Spec{URL: "file://" + r.origin, Folder: "web", PollInterval: "3m", Submodules: new(false)})
	if err != nil || repo.Submodules || repo.PollInterval != "3m" {
		t.Fatal(repo, err)
	}
	if err := os.WriteFile(filepath.Join(r.data, gitpkg.SettingsName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Connect(context.Background(), Spec{URL: "file://" + r.origin, Branch: "main"}); err == nil {
		t.Fatal("connected while the settings cannot be read")
	}
}

func (r *rig) placeToken(id string, c PlaceChange) string {
	r.t.Helper()
	review, err := r.s.ReviewPlace(context.Background(), id, c)
	if err != nil {
		r.t.Fatal(err)
	}
	return review.Token
}
