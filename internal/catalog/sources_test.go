package catalog

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// fakeGit "clones" by writing the files of the repository it is given.
type fakeGit struct {
	files map[string]string
	link  string
	err   error
}

func (g *fakeGit) Clone(_ context.Context, _, _, dir string) error {
	for name, content := range g.files {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			return err
		}
	}
	if g.link != "" {
		if err := os.Symlink(g.link, filepath.Join(dir, "linked")); err != nil {
			return err
		}
	}
	return g.err
}

func TestSources(t *testing.T) {
	outside := t.TempDir()
	for name, content := range map[string]string{"app.json": meta(portInput), RecipeFile: goodRecipe} {
		if err := os.WriteFile(filepath.Join(outside, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git := &fakeGit{files: map[string]string{"README.md": "x"}}
	s := NewSources(t.TempDir(), git)
	ctx := context.Background()

	if _, err := s.Add(ctx, "https://example.com/r.git", ""); !errors.Is(err, ErrNoApps) {
		t.Fatal(err)
	}
	git.files = map[string]string{"app/app.json": meta(portInput), "app/" + RecipeFile: goodRecipe}
	git.link = outside // a folder outside the clone is not an app of it
	source, err := s.Add(ctx, "https://example.com/r.git", "")
	if err != nil || source.Branch != "main" {
		t.Fatal(source, err)
	}
	if _, err := s.Add(ctx, "https://example.com/r.git", "main"); !errors.Is(err, ErrSourceExists) {
		t.Fatal(err)
	}
	apps, broken, err := s.Read(source.ID)
	if err != nil || len(apps) != 1 || len(broken) != 0 || apps[0].ID != "app" {
		t.Fatal(apps, broken, err)
	}

	// A failed refresh keeps the copy.
	git.err = errors.New("offline")
	if err := s.Refresh(ctx, source.ID); err == nil {
		t.Fatal("refresh succeeded")
	}
	if apps, _, _ := s.Read(source.ID); len(apps) != 1 {
		t.Fatal("copy lost")
	}
	if _, _, err := s.Read("../x"); !errors.Is(err, ErrSourceNotFound) {
		t.Fatal(err)
	}
	if err := s.Remove(source.ID); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(s.dir); len(left) != 0 {
		t.Fatal("left behind", left)
	}
	if list, err := s.List(); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
}
