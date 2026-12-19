package hostdeploy

import (
	"archive/tar"
	"io"
	"os"
	"path/filepath"
	"strings"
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
	r, err := ArchiveDir(root, "")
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

// A submodule's .git is a file and a nested checkout's is a folder; neither is
// packed, and the files beside them still are.
func TestArchiveDirSkipsGitAtAnyDepth(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "sub", "inner", ".git", "objects"), 0o755)
	os.WriteFile(filepath.Join(root, "sub", "inner", ".git", "objects", "o"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, "sub", ".git"), []byte("gitdir: ../../.git/modules/sub\n"), 0o644)
	os.WriteFile(filepath.Join(root, "sub", "a.pkl"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, "sub", "inner", "b.pkl"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, "sub", "z.pkl"), []byte("x"), 0o644)
	r, err := ArchiveDir(root, "")
	if err != nil {
		t.Fatal(err)
	}
	got := names(t, r)
	for name := range got {
		if strings.Contains(name, ".git") {
			t.Fatalf("%s was packed: %v", name, got)
		}
	}
	if got["sub/a.pkl"] != tar.TypeReg || got["sub/z.pkl"] != tar.TypeReg || got["sub/inner/b.pkl"] != tar.TypeReg {
		t.Fatalf("files beside .git were lost: %v", got)
	}
}

func TestArchiveDirRefusesOddFiles(t *testing.T) {
	root := t.TempDir()
	if err := mkfifo(filepath.Join(root, "pipe")); err != nil {
		t.Skip(err)
	}
	if _, err := ArchiveDir(root, ""); err == nil {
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

func TestArchiveDirRefusesAFolderThatGoesThroughALink(t *testing.T) {
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret"), []byte("hush"), 0o600)
	repo := t.TempDir()
	os.Symlink(outside, filepath.Join(repo, "stacks"))
	os.MkdirAll(filepath.Join(repo, "real"), 0o755)
	os.Symlink(outside, filepath.Join(repo, "real", "deeper"))
	for _, folder := range []string{"stacks", "stacks/x", "real/deeper", "../x", "/stacks"} {
		if r, err := ArchiveDir(repo, folder); err == nil {
			r.Close()
			t.Fatalf("folder %q was packed", folder)
		}
	}
	// A folder that is a plain path inside the repository still works.
	os.WriteFile(filepath.Join(repo, "real", "compose.pkl"), []byte("x"), 0o644)
	r, err := ArchiveDir(repo, "real")
	if err != nil {
		t.Fatal(err)
	}
	got := names(t, r)
	if got["compose.pkl"] != tar.TypeReg || got["deeper"] != tar.TypeSymlink {
		t.Fatalf("archive: %v", got)
	}
}

// A link to a folder outside, such as Brine's own data, is sent as a link and
// never read through.
func TestArchiveDirNeverReadsThroughLinks(t *testing.T) {
	data := t.TempDir()
	os.WriteFile(filepath.Join(data, "credentials.json"), []byte("TOPSECRET"), 0o600)
	repo := t.TempDir()
	os.Symlink(data, filepath.Join(repo, "data"))
	os.Symlink(filepath.Join(data, "credentials.json"), filepath.Join(repo, "cred"))
	os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("x"), 0o644)
	r, err := ArchiveDir(repo, "")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	body, _ := io.ReadAll(r)
	if strings.Contains(string(body), "TOPSECRET") {
		t.Fatal("a file behind a link was packed")
	}
}

// A file swapped for a link after it was looked at is not packed.
func TestArchiveDirRefusesASwapDuringThePack(t *testing.T) {
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret"), []byte("TOPSECRET"), 0o600)
	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("x"), 0o644)
	beforeOpen = func(p string) {
		os.Remove(filepath.Join(repo, p))
		os.Symlink(filepath.Join(outside, "secret"), filepath.Join(repo, p))
	}
	defer func() { beforeOpen = nil }()
	if r, err := ArchiveDir(repo, ""); err == nil {
		body, _ := io.ReadAll(r)
		r.Close()
		t.Fatalf("a swapped file was packed: %d bytes", len(body))
	}
}
