package hostdeploy

import (
	"archive/tar"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/testutil"
)

// everything names every file, link and odd file under folder, as the tests
// before ArchiveDir took a list of files packed the whole folder.
func everything(repo, folder string) []string {
	var out []string
	base := filepath.Join(repo, folder)
	filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(base, p)
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	return out
}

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
	t.Parallel()
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, ".git"), 0o755)
	os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("x"), 0o644)
	os.MkdirAll(filepath.Join(root, "conf"), 0o755)
	os.WriteFile(filepath.Join(root, "compose.pkl"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, "conf", "a.env"), []byte("A=1"), 0o600)
	os.Symlink("conf/a.env", filepath.Join(root, "link"))
	r, err := ArchiveDir(root, "", everything(root, ""), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := names(t, r)
	if _, ok := got[".git/HEAD"]; ok {
		t.Fatal(".git was packed")
	}
	// A link inside the project is sent as a link, not followed.
	if got["link"] != tar.TypeSymlink || got["compose.pkl"] != tar.TypeReg || got["conf/a.env"] != tar.TypeReg {
		t.Fatalf("archive: %v", got)
	}
}

// A submodule's .git is a file and a nested checkout's is a folder; neither is
// packed, and the files beside them still are.
func TestArchiveDirSkipsGitAtAnyDepth(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "sub", "inner", ".git", "objects"), 0o755)
	os.WriteFile(filepath.Join(root, "sub", "inner", ".git", "objects", "o"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, "sub", ".git"), []byte("gitdir: ../../.git/modules/sub\n"), 0o644)
	os.WriteFile(filepath.Join(root, "sub", "a.pkl"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, "sub", "inner", "b.pkl"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, "sub", "z.pkl"), []byte("x"), 0o644)
	r, err := ArchiveDir(root, "", everything(root, ""), nil)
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
	t.Parallel()
	root := t.TempDir()
	if err := mkfifo(filepath.Join(root, "pipe")); err != nil {
		t.Skip(err)
	}
	if _, err := ArchiveDir(root, "", everything(root, ""), nil); err == nil {
		t.Fatal("a named pipe was packed")
	}
}

func TestArchiveRemovesItsTemporaryFile(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret"), []byte("hush"), 0o600)
	repo := t.TempDir()
	os.Symlink(outside, filepath.Join(repo, "stacks"))
	os.MkdirAll(filepath.Join(repo, "real"), 0o755)
	os.Symlink(outside, filepath.Join(repo, "real", "deeper"))
	for _, folder := range []string{"stacks", "stacks/x", "real/deeper", "../x", "/stacks"} {
		if r, err := ArchiveDir(repo, folder, everything(repo, folder), nil); err == nil {
			r.Close()
			t.Fatalf("folder %q was packed", folder)
		}
	}
	// A folder that is a plain path inside the repository still works, unless a
	// file in it is a link the agent would refuse.
	os.WriteFile(filepath.Join(repo, "real", "compose.pkl"), []byte("x"), 0o644)
	if r, err := ArchiveDir(repo, "real", everything(repo, "real"), nil); err == nil || !strings.Contains(err.Error(), "deeper") {
		if r != nil {
			r.Close()
		}
		t.Fatalf("a link out of the folder was packed: %v", err)
	}
	os.Remove(filepath.Join(repo, "real", "deeper"))
	r, err := ArchiveDir(repo, "real", everything(repo, "real"), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := names(t, r)
	if got["compose.pkl"] != tar.TypeReg {
		t.Fatalf("archive: %v", got)
	}
}

// A link to a folder outside, such as Brine's own data, is refused, and nothing
// behind it is read.
func TestArchiveDirNeverReadsThroughLinks(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	os.WriteFile(filepath.Join(data, "credentials.json"), []byte("TOPSECRET"), 0o600)
	repo := t.TempDir()
	os.Symlink(data, filepath.Join(repo, "data"))
	os.Symlink(filepath.Join(data, "credentials.json"), filepath.Join(repo, "cred"))
	os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("x"), 0o644)
	r, err := ArchiveDir(repo, "", everything(repo, ""), nil)
	if err == nil {
		r.Close()
		t.Fatal("a link out of the project was packed")
	}
	if strings.Contains(err.Error(), "TOPSECRET") || strings.Contains(err.Error(), data) {
		t.Fatalf("the refusal shows where the link points: %v", err)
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
	if r, err := ArchiveDir(repo, "", everything(repo, ""), nil); err == nil {
		body, _ := io.ReadAll(r)
		r.Close()
		t.Fatalf("a swapped file was packed: %d bytes", len(body))
	}
}

// Only the named files are packed. What a container left in the folder through
// a relative bind mount, a folder nobody can read and a socket, is not read.
func TestArchiveDirPacksOnlyTheNamedFiles(t *testing.T) {
	t.Parallel()
	// Short, so that a socket's path fits (about 104 bytes on macOS).
	repo, mkErr := os.MkdirTemp("/tmp", "ad")
	if mkErr != nil {
		t.Fatal(mkErr)
	}
	t.Cleanup(func() { os.RemoveAll(repo) })
	app := filepath.Join(repo, "apps", "db")
	os.MkdirAll(filepath.Join(app, "conf"), 0o755)
	os.WriteFile(filepath.Join(app, "main.pkl"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(app, "conf", "db.env"), []byte("A=1"), 0o644)
	os.Symlink("conf/db.env", filepath.Join(app, "env"))
	// A database's data folder, private to the container's user.
	os.MkdirAll(filepath.Join(app, "data", "base"), 0o700)
	os.WriteFile(filepath.Join(app, "data", "base", "1"), []byte("ROWS"), 0o600)
	os.Chmod(filepath.Join(app, "data"), 0o700)
	locked := filepath.Join(app, "locked")
	os.MkdirAll(locked, 0o755)
	os.WriteFile(filepath.Join(locked, "wal"), []byte("ROWS"), 0o600)
	os.Chmod(locked, 0)
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	if l, err := net.Listen("unix", filepath.Join(app, "s")); err == nil {
		defer l.Close()
	} else {
		t.Fatalf("no socket: %v", err)
	}
	if err := mkfifo(filepath.Join(app, "pipe")); err != nil {
		t.Fatalf("no pipe: %v", err)
	}
	// Tracked but deleted in the checkout, and a folder that became a link.
	os.Symlink(t.TempDir(), filepath.Join(app, "moved"))
	tracked := []string{"main.pkl", "conf/db.env", "env", "gone.pkl", "moved/a.pkl", "../escape", "/abs"}
	r, err := ArchiveDir(repo, "apps/db", tracked, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	body, _ := io.ReadAll(r)
	if strings.Contains(string(body), "ROWS") {
		t.Fatal("container data was packed")
	}
	r2, _ := ArchiveDir(repo, "apps/db", tracked, nil)
	got := names(t, r2)
	want := map[string]byte{"main.pkl": tar.TypeReg, "conf/": tar.TypeDir, "conf/db.env": tar.TypeReg, "env": tar.TypeSymlink}
	if len(got) != len(want) {
		t.Fatalf("archive: %v", got)
	}
	for name, typ := range want {
		if got[name] != typ {
			t.Fatalf("archive: %v", got)
		}
	}
	// A named file that is not a file or a link is still refused.
	if err := mkfifo(filepath.Join(app, "named.pipe")); err == nil {
		if r, err := ArchiveDir(repo, "apps/db", []string{"main.pkl", "named.pipe"}, nil); err == nil {
			r.Close()
			t.Fatal("a named pipe was packed")
		}
	}
}

// A link the agent would refuse is refused here, naming the file in the stack
// and not where the link points.
func TestArchiveDirRefusesLinksTheAgentRefuses(t *testing.T) {
	t.Parallel()
	for name, target := range map[string]string{
		"escape":   "../../outside-synthetic",
		"absolute": "/etc/outside-synthetic",
		"dangling": "nowhere-synthetic",
		"loop":     "loop",
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			os.WriteFile(filepath.Join(root, "compose.pkl"), []byte("x"), 0o644)
			testutil.OK(t, os.Symlink(target, filepath.Join(root, "bad.pkl")))
			_, err := ArchiveDir(root, "", everything(root, ""), nil)
			if err == nil || !strings.Contains(err.Error(), "bad.pkl") || strings.Contains(err.Error(), "synthetic") || strings.Contains(err.Error(), "/etc") {
				t.Fatalf("got %v", err)
			}
		})
	}
}
