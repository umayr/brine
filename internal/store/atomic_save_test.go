//go:build unix

package store

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// limitFileSize makes every write past n bytes of a file fail, as a full disk
// does part of the way through a save.
func limitFileSize(t *testing.T, n uint64) (restore func()) {
	t.Helper()
	var old unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_FSIZE, &old); err != nil {
		t.Fatal(err)
	}
	limit := old
	limit.Cur = n
	if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &limit); err != nil {
		t.Skip("file size cannot be limited here:", err)
	}
	restore = func() { _ = unix.Setrlimit(unix.RLIMIT_FSIZE, &old) }
	t.Cleanup(restore)
	return restore
}

// The limit is the whole process's, and go test's own log of the files a test
// opens would run into it. So the test runs in a process of its own, which has
// no such log.
func TestFailedSaveKeepsTheOldFile(t *testing.T) {
	const child = "BRINE_TEST_FILE_SIZE_LIMIT"
	if os.Getenv(child) == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
		cmd.Env = append(os.Environ(), child+"=1")
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()+"/entrypoint") {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	dir := t.TempDir()
	st, err := newNameStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	old := strings.Repeat("o", 5000)
	next := strings.Repeat("n", 5000)
	if _, err := st.Create("demo", old); err != nil {
		t.Fatal(err)
	}
	folder := st.stackDir("demo")
	for _, name := range []string{"nginx.conf", "conf/app.conf"} {
		if err := st.WriteFile("demo", name, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(folder, "lib"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "lib", "x.pkl"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	recipes, err := NewFSRecipeStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	block, err := recipes.Create("Block", "", "", old)
	if err != nil {
		t.Fatal(err)
	}
	saves := map[string]struct {
		path string
		save func() error
	}{
		"entrypoint":     {"compose.pkl", func() error { _, err := st.Update("demo", next); return err }},
		"file":           {"nginx.conf", func() error { return st.WriteFile("demo", "nginx.conf", next) }},
		"kept file":      {"conf/app.conf", func() error { return st.WriteFile("demo", "conf/app.conf", next) }},
		"nested module":  {"lib/x.pkl", func() error { return st.WriteLocalEditorFile("demo", "lib/x.pkl", next) }},
		"building block": {recipes.bodyPath(block.Slug), func() error { _, err := recipes.Update(block.Slug, next); return err }},
	}
	for label, c := range saves {
		t.Run(label, func(t *testing.T) {
			path := c.path
			if !filepath.IsAbs(path) {
				path = filepath.Join(folder, path)
			}
			restore := limitFileSize(t, 1000)
			err := c.save()
			restore()
			if err == nil {
				t.Fatal("the failed save was reported as done")
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != old {
				t.Fatalf("old file lost: %d bytes, %v", len(got), err)
			}
			entries, err := os.ReadDir(filepath.Dir(path))
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), ".") {
					t.Fatalf("temporary file left: %s", e.Name())
				}
			}
		})
	}
}

func TestSaveKeepsModeAndRefusesLinks(t *testing.T) {
	st, err := newNameStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stack, err := st.Create("demo", "a")
	if err != nil {
		t.Fatal(err)
	}
	path := stack.PklPath
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Update("demo", "b"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatal("mode was not kept:", info.Mode(), err)
	}
	// A second name for the file, or a link in its place, is still refused.
	other := filepath.Join(t.TempDir(), "other")
	if err := os.Link(path, other); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Update("demo", "c"); err == nil {
		t.Fatal("a file with two names was written")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, path); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Update("demo", "c"); err == nil {
		t.Fatal("a link was written through")
	}
	if got, _ := os.ReadFile(other); string(got) != "b" {
		t.Fatal("the link's target changed:", string(got))
	}
}
