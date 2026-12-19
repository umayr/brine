//go:build unix

package git

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// Brine's checkouts have no folder that group or others can write, whatever the
// umask, so Dill accepts a stack's folder for its relative bind mounts. A
// checkout made before is put right by the next pull, and a folder Git does not
// track is left alone.
func TestCheckoutFoldersAreNotWritableByOthers(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	source := repo(t)
	if err := os.MkdirAll(filepath.Join(source, "apps", "db"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "apps", "db", "main.pkl"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, source, "add", "apps")
	gitCmd(t, source, "commit", "-m", "apps")
	branch := gitCmd(t, source, "symbolic-ref", "--short", "HEAD")
	branch = branch[:len(branch)-1]

	old := syscall.Umask(0o002)
	defer syscall.Umask(old)
	clone := filepath.Join(t.TempDir(), "clone")
	if err := New().Clone(context.Background(), source, branch, clone); err != nil {
		t.Fatal(err)
	}
	mode := func(rel string) os.FileMode {
		t.Helper()
		info, err := os.Lstat(filepath.Join(clone, rel))
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}
	for _, d := range []string{".", "apps", "apps/db"} {
		if m := mode(d); m&0o022 != 0 {
			t.Fatalf("%s is %o after a clone under umask 002", d, m)
		}
	}

	// A checkout made before, with a folder others can write, and a bind
	// mount's data folder that Git does not track.
	if err := os.Chmod(filepath.Join(clone, "apps", "db"), 0o777); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(clone, "apps", "db", "data")
	if err := os.Mkdir(data, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(data, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "rows"), []byte("ROWS"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The data folder makes the checkout dirty, so the pull is refused; the
	// folder is put right all the same.
	if _, err := New().Pull(context.Background(), clone); err == nil {
		t.Fatal("pulled over an untracked folder")
	}
	if m := mode("apps/db"); m != 0o755 {
		t.Fatalf("apps/db is %o after the next pull, want 755", m)
	}
	if m := mode("apps/db/data"); m != 0o777 {
		t.Fatalf("an untracked folder was changed: %o", m)
	}
}
