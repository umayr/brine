package hostdeploy

import (
	"archive/tar"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func names(t *testing.T, r io.ReadCloser) map[string]byte {
	t.Helper()
	defer r.Close()
	out := map[string]byte{}
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out[h.Name] = h.Typeflag
	}
}

func TestArchiveDirKeepsLinksAndSkipsGit(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, ".git"), 0o755)
	os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("x"), 0o644)
	os.MkdirAll(filepath.Join(root, "conf"), 0o755)
	os.WriteFile(filepath.Join(root, "compose.pkl"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, "conf", "a.env"), []byte("A=1"), 0o600)
	os.Symlink("conf/a.env", filepath.Join(root, "link"))
	os.Symlink("../../outside", filepath.Join(root, "escape"))
	r, err := ArchiveDir(root)
	if err != nil {
		t.Fatal(err)
	}
	got := names(t, r)
	if _, ok := got[".git/HEAD"]; ok {
		t.Fatal(".git was packed")
	}
	// The agent refuses a link that leaves the project; it is sent, not followed.
	if got["link"] != tar.TypeSymlink || got["escape"] != tar.TypeSymlink || got["compose.pkl"] != tar.TypeReg || got["conf/a.env"] != tar.TypeReg {
		t.Fatalf("archive: %v", got)
	}
}

func TestArchiveDirRefusesOddFiles(t *testing.T) {
	root := t.TempDir()
	if err := mkfifo(filepath.Join(root, "pipe")); err != nil {
		t.Skip(err)
	}
	if _, err := ArchiveDir(root); err == nil {
		t.Fatal("a named pipe was packed")
	}
}

func TestArchiveRemovesItsTemporaryFile(t *testing.T) {
	r, err := ArchiveFiles([]string{"compose.pkl"}, func(string) (string, error) { return "x", nil })
	if err != nil {
		t.Fatal(err)
	}
	path := r.(tempFile).Name()
	r.Close()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("temporary archive left behind: %v", err)
	}
}
