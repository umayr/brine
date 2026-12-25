package deploys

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

	"github.com/umayr/brine/internal/store"
)

// A module below the top level is part of what a workspace stack deploys, on
// this machine and on a host: the archive carries lib/x.pkl, and not what a
// container keeps in a data folder.
func TestWorkspaceArchiveCarriesNestedModules(t *testing.T) {
	r := newRig(t)
	stack, _ := r.stacks.Get("web")
	folder := filepath.Dir(stack.PklPath)
	for p, c := range map[string]string{"lib/x.pkl": "x = 1\n", "lib/deep/PklProject": "p\n", "data/db/blob.bin": "binary", "data/notes.txt": "n", ".git/config.pkl": "no"} {
		if err := os.MkdirAll(filepath.Join(folder, filepath.Dir(p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, p), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	archive := func() (map[string]string, error) {
		src, err := r.Source(context.Background(), stack, nil)
		if err != nil {
			return nil, err
		}
		rc, err := src.Archive()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		got := map[string]string{}
		tr := tar.NewReader(rc)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				return got, nil
			}
			if err != nil {
				return nil, err
			}
			b, _ := io.ReadAll(tr)
			got[h.Name] = string(b)
		}
	}
	got, err := archive()
	if err != nil {
		t.Fatal(err)
	}
	if got["lib/x.pkl"] != "x = 1\n" || got["lib/deep/PklProject"] != "p\n" || got["compose.pkl"] == "" || len(got) != 3 {
		t.Fatalf("archive = %v", got)
	}
	// A module that is a link is a source that cannot be read.
	outside := filepath.Join(t.TempDir(), "o.pkl")
	os.WriteFile(outside, []byte("o"), 0o600)
	if err := os.Symlink(outside, filepath.Join(folder, "lib", "link.pkl")); err != nil {
		t.Fatal(err)
	}
	if _, err := archive(); err == nil || !strings.Contains(err.Error(), "lib/link.pkl") {
		t.Fatalf("link: %v", err)
	}
}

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
			r := newRig(t)
			repo, err := r.stacks.RepoDir("g")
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
			if _, err = r.stacks.CreateFromGit("g", &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main", Folder: "apps/db"}, "compose.pkl"); err != nil {
				t.Fatal(err)
			}
			// An editor file nobody committed.
			if err = c.make(t, app); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(filepath.Join(app, "extra.pkl"), 0o600) })
			stack, err := r.stacks.Get("g")
			if err != nil {
				t.Fatal(err)
			}
			src, err := r.Source(context.Background(), stack, nil)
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

// A Git stack sends what Git tracks in its folder and the files Brine's editor
// wrote there, never the data a container keeps there through a relative bind
// mount, even when nobody can read it.
func TestGitStackSendsItsSourceNotItsBindData(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	r := newRig(t)
	repo, _ := r.stacks.RepoDir("g")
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
	if _, err := r.stacks.CreateFromGit("g", &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main", Folder: "apps/db"}, "compose.pkl"); err != nil {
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
	if err := r.stacks.WriteFile("g", "extra.pkl", "x = 1\n"); err != nil {
		t.Fatal(err)
	}
	st, err := r.stacks.Get("g")
	if err != nil {
		t.Fatal(err)
	}
	src, err := r.Source(context.Background(), st, nil)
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
	r := newRig(t)
	repo, _ := r.stacks.RepoDir("g")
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
	if _, err := r.stacks.CreateFromGit("g", &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main", Folder: "./apps/db"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	st, err := r.stacks.Get("g")
	if err != nil {
		t.Fatal(err)
	}
	src, err := r.Source(context.Background(), st, nil)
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
