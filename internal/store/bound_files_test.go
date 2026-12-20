package store_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/store"
)

func newBoundStore(t *testing.T) (*store.FSStore, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("web", "x"); err != nil {
		t.Fatal(err)
	}
	return st, filepath.Join(dir, "stacks", "web")
}

func TestWorkspaceStackKeepsABoundConfig(t *testing.T) {
	st, folder := newBoundStore(t)
	if err := st.WriteFile("web", "nginx.conf", "server {}\n"); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteFile("web", "PklProject", "amends \"pkl:Project\"\n"); err != nil {
		t.Fatal(err)
	}
	files, err := st.SourceFiles("web")
	if err != nil || !slices.Equal(files, []string{"PklProject", "compose.pkl", "nginx.conf"}) {
		// Directory order is the file system's.
		if err != nil || len(files) != 3 {
			t.Fatalf("files = %v, %v", files, err)
		}
	}
	if got, err := st.ReadFile("web", "nginx.conf"); err != nil || got != "server {}\n" {
		t.Fatalf("read: %q %v", got, err)
	}
	if info, err := os.Stat(filepath.Join(folder, "nginx.conf")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("stat: %v %v", info, err)
	}
	// The entrypoint stays Pkl.
	if err := st.SetEntrypoint("web", "nginx.conf"); err == nil {
		t.Error("a config was made the entrypoint")
	}
	if err := st.DeleteFile("web", "nginx.conf"); err != nil {
		t.Fatal(err)
	}
	if files, _ := st.Files("web"); slices.Contains(files, "nginx.conf") {
		t.Fatalf("still listed: %v", files)
	}
}

func TestWorkspaceStackRefusesWhatIsNotPlainText(t *testing.T) {
	st, _ := newBoundStore(t)
	for name, content := range map[string]string{"cert.pem": "a\x00b", "latin.conf": "caf\xe9"} {
		if err := st.WriteFile("web", name, content); err == nil || !strings.Contains(err.Error(), "not text") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := st.WriteFile("web", "big.conf", strings.Repeat("x", 4<<20+1)); err == nil {
		t.Error("a file over the source size was kept")
	}
	if files, _ := st.Files("web"); len(files) != 1 {
		t.Fatalf("a refused write left a file: %v", files)
	}
}

func TestWorkspaceStackKeepsAtMost128Files(t *testing.T) {
	st, _ := newBoundStore(t)
	for i := 1; i < 128; i++ { // compose.pkl is the first
		if err := st.WriteFile("web", "f"+strings.Repeat("a", i%50)+string(rune('a'+i%26))+strings.Repeat("0", i/26)+".conf", "x"); err != nil {
			t.Fatalf("file %d: %v", i, err)
		}
	}
	if files, _ := st.Files("web"); len(files) != 128 {
		t.Fatalf("%d files", len(files))
	}
	if err := st.WriteFile("web", "one-more.conf", "x"); err == nil {
		t.Error("a 129th file was kept")
	}
	// A file already there may still be edited.
	if err := st.WriteFile("web", "compose.pkl", "y"); err != nil {
		t.Errorf("edit at the limit: %v", err)
	}
}

// A folder a container made in the stack's folder, or a link, is never
// touched: the write refuses and the folder keeps what it had.
func TestWorkspaceWriteNeverTouchesAFolderOrFollowsALink(t *testing.T) {
	st, folder := newBoundStore(t)
	data := filepath.Join(folder, "data")
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "keep.txt"), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteFile("web", "data", "x"); err == nil {
		t.Error("a folder was written as a file")
	}
	if got, err := os.ReadFile(filepath.Join(data, "keep.txt")); err != nil || string(got) != "data" {
		t.Fatalf("the folder was touched: %q %v", got, err)
	}
	if files, _ := st.Files("web"); slices.Contains(files, "data") {
		t.Fatalf("a folder is listed: %v", files)
	}

	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(folder, "linked.conf")); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteFile("web", "linked.conf", "changed"); err == nil {
		t.Error("a link was followed")
	}
	if got, _ := os.ReadFile(outside); string(got) != "outside" {
		t.Fatalf("the file behind the link was written: %q", got)
	}
	if _, err := st.SourceFiles("web"); err == nil {
		t.Error("a link among the files is a source that cannot be read")
	}
}

// A Git stack's folder is a checkout: the editor still writes Pkl files only.
func TestGitStackKeepsOnlyPklFiles(t *testing.T) {
	dir := t.TempDir()
	st, err := store.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	repo, err := st.RepoDir("repo")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateFromGit("repo", &store.GitSource{URL: "https://example.invalid/repo.git"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteFile("repo", "nginx.conf", "x"); err == nil {
		t.Error("a Git stack accepted a config")
	}
}
