package web

import (
	"archive/tar"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/store"
)

// A Git stack sends its tracked files and the files Brine's editor wrote beside
// them. An editor file that cannot be opened, or a link that is absolute,
// leaves the folder, points at nothing or loops, is a source that cannot be
// read, named by its file; a relative link that stays inside the folder is
// still sent, as the tracked ones are.
func TestGitStackEditorFilesAreSentStrictly(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	cases := []struct {
		name   string
		make   func(t *testing.T, dir string) error
		failed string // the file the error names; empty when the archive is built
	}{
		{"unreadable file", func(t *testing.T, dir string) error {
			if os.Geteuid() == 0 {
				t.Skip("root reads everything")
			}
			return os.WriteFile(filepath.Join(dir, "extra.pkl"), []byte("x"), 0)
		}, "extra.pkl"},
		{"absolute link", func(t *testing.T, dir string) error {
			return os.Symlink("/etc/outside-synthetic", filepath.Join(dir, "extra.pkl"))
		}, "extra.pkl"},
		{"escaping link", func(t *testing.T, dir string) error {
			return os.Symlink("../../outside-synthetic", filepath.Join(dir, "extra.pkl"))
		}, "extra.pkl"},
		{"dangling link", func(t *testing.T, dir string) error {
			return os.Symlink("nowhere-synthetic.pkl", filepath.Join(dir, "extra.pkl"))
		}, "extra.pkl"},
		{"looping link", func(t *testing.T, dir string) error {
			return os.Symlink("extra.pkl", filepath.Join(dir, "extra.pkl"))
		}, "extra.pkl"},
		{"link inside the folder", func(t *testing.T, dir string) error {
			return os.Symlink("compose.pkl", filepath.Join(dir, "extra.pkl"))
		}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newDeployRig(t)
			r.handler.git = gitpkg.New()
			repo, err := r.store.RepoDir("g")
			if err != nil {
				t.Fatal(err)
			}
			app := filepath.Join(repo, "apps", "db")
			if err = os.MkdirAll(app, 0o700); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(app, "compose.pkl"), []byte("amends \"dill.pkl\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			git := func(args ...string) {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-c", "user.email=t@example.invalid", "-c", "user.name=t"}, args...)...)
				cmd.Dir = repo
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v %s", args, err, out)
				}
			}
			git("init", "-q")
			git("add", ".")
			git("commit", "-q", "-m", "source")
			if _, err = r.store.CreateFromGit("g", &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main", Folder: "apps/db"}, "compose.pkl"); err != nil {
				t.Fatal(err)
			}
			// An editor file nobody committed.
			if err = c.make(t, app); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(filepath.Join(app, "extra.pkl"), 0o600) })
			stack, err := r.store.Get("g")
			if err != nil {
				t.Fatal(err)
			}
			src, err := r.handler.hostSource(context.Background(), stack)
			if err != nil {
				t.Fatal(err)
			}
			archive, err := src.Archive()
			if c.failed != "" {
				if err == nil {
					archive.Close()
					t.Fatal("the archive was built")
				}
				if !strings.Contains(err.Error(), c.failed) || strings.Contains(err.Error(), "synthetic") || strings.Contains(err.Error(), app) {
					t.Fatalf("the error: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("a link inside the folder was refused: %v", err)
			}
			defer archive.Close()
			tr := tar.NewReader(archive)
			found := false
			for {
				h, err := tr.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if h.Name == "extra.pkl" && h.Typeflag == tar.TypeSymlink {
					found = true
				}
			}
			if !found {
				t.Fatal("the link inside the folder was not sent")
			}
		})
	}
}
