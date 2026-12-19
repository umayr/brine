package web

import (
	"archive/tar"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/store"
)

// A Git stack sends what Git tracks in its folder and the files Brine's editor
// wrote there, never the data a container keeps there through a relative bind
// mount, even when nobody can read it.
func TestGitStackSendsItsSourceNotItsBindData(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	r := newDeployRig(t)
	r.handler.git = gitpkg.New()
	repo, _ := r.store.RepoDir("g")
	app := filepath.Join(repo, "apps", "db")
	if err := os.MkdirAll(filepath.Join(app, "conf"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"compose.pkl": "amends \"dill.pkl\"\n", "conf/db.env": "A=1\n"} {
		if err := os.WriteFile(filepath.Join(app, filepath.FromSlash(name)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-c", "user.email=t@example.invalid", "-c", "user.name=t"}, args...)...)
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-q", "-m", "source")
	if _, err := r.store.CreateFromGit("g", &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main", Folder: "apps/db"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	// What the container wrote, and a file the editor added and nobody pushed.
	data := filepath.Join(app, "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "rows"), []byte("ROWS"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(data, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(data, 0o700) })
	if err := r.store.WriteFile("g", "extra.pkl", "x = 1\n"); err != nil {
		t.Fatal(err)
	}
	st, err := r.store.Get("g")
	if err != nil {
		t.Fatal(err)
	}
	src, err := r.handler.hostSource(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := src.Archive()
	if err != nil {
		t.Fatalf("the unreadable data folder broke the archive: %v", err)
	}
	defer archive.Close()
	var got []string
	tr := tar.NewReader(archive)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, h.Name)
	}
	sort.Strings(got)
	if want := "compose.pkl conf/ conf/db.env extra.pkl"; strings.Join(got, " ") != want {
		t.Fatalf("archive %q, want %s", got, want)
	}
}

// A Git folder that holds no tracked file is refused rather than sent as a
// project of the editor's files alone.
func TestGitStackWithNoTrackedFilesIsRefused(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	r := newDeployRig(t)
	r.handler.git = gitpkg.New()
	repo, _ := r.store.RepoDir("g")
	if err := os.MkdirAll(filepath.Join(repo, "apps", "db"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "README"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "apps", "db", "compose.pkl"), []byte("x = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "README"}, {"-c", "user.email=t@example.invalid", "-c", "user.name=t", "commit", "-q", "-m", "readme"}} {
		c := exec.Command("git", args...)
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	if _, err := r.store.CreateFromGit("g", &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main", Folder: "./apps/db"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	st, err := r.store.Get("g")
	if err != nil {
		t.Fatal(err)
	}
	src, err := r.handler.hostSource(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	if a, err := src.Archive(); err == nil || !strings.Contains(err.Error(), "no files are tracked by Git in ./apps/db") {
		if a != nil {
			a.Close()
		}
		t.Fatalf("an untracked folder was sent: %v", err)
	}
}
