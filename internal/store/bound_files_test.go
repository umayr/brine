package store_test

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

func newBoundStore(t *testing.T) (*store.FSStore, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := testutil.NewFSStore(dir)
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
	if s, _ := st.Get("web"); !slices.Equal(s.SourceFiles, []string{"nginx.conf"}) {
		t.Fatalf("a Pkl file is recorded as a plain file: %v", s.SourceFiles)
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
	if err := st.WriteFile("web", "linked.conf", "mine"); err != nil {
		t.Fatal(err)
	}
	// The file Brine kept is swapped for a link: neither a write nor a deploy
	// follows it.
	if err := os.Remove(filepath.Join(folder, "linked.conf")); err != nil {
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

// A file a container wrote into the folder, such as ./acme.json from a relative
// bind, is not the stack's: it is not listed, read, sent, overwritten or
// deleted through Brine, and Brine keeps only what its editor made.
func TestWorkspaceFolderFilesBrineDidNotMakeAreLeftAlone(t *testing.T) {
	st, folder := newBoundStore(t)
	if err := os.WriteFile(filepath.Join(folder, "acme.json"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if files, err := st.SourceFiles("web"); err != nil || slices.Contains(files, "acme.json") {
		t.Fatalf("source files = %v, %v", files, err)
	}
	if _, err := st.ReadFile("web", "acme.json"); err == nil {
		t.Error("a file Brine did not make was read")
	}
	if err := st.WriteFile("web", "acme.json", "x"); err == nil || !strings.Contains(err.Error(), "acme.json") {
		t.Errorf("a file Brine did not make was written over: %v", err)
	}
	if err := st.DeleteFile("web", "acme.json"); err == nil {
		t.Error("a file Brine did not make was deleted")
	}
	if got, _ := os.ReadFile(filepath.Join(folder, "acme.json")); string(got) != "secret" {
		t.Fatalf("the file changed: %q", got)
	}
}

// A file Brine made is the stack's until it is deleted; the record goes with it.
func TestWorkspaceKeptFilesAreRecorded(t *testing.T) {
	st, folder := newBoundStore(t)
	if err := st.WriteFile("web", "nginx.conf", "a"); err != nil {
		t.Fatal(err)
	}
	if s, _ := st.Get("web"); !slices.Equal(s.SourceFiles, []string{"nginx.conf"}) {
		t.Fatalf("record = %v", s.SourceFiles)
	}
	if err := st.WriteFile("web", "nginx.conf", "b"); err != nil {
		t.Fatalf("edit of a kept file: %v", err)
	}
	if err := st.DeleteFile("web", "nginx.conf"); err != nil {
		t.Fatal(err)
	}
	if s, _ := st.Get("web"); len(s.SourceFiles) != 0 {
		t.Fatalf("record = %v", s.SourceFiles)
	}
	// What is on disk without a record is not the stack's, even if it has a kept name.
	if err := os.WriteFile(filepath.Join(folder, "nginx.conf"), []byte("theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteFile("web", "nginx.conf", "mine"); err == nil {
		t.Error("an unrecorded file was written over")
	}
}

// meta.json is the stack's metadata in any spelling, and a name that differs
// only in case from a file already there is refused: they are one file on a
// case-insensitive file system.
func TestWorkspaceNamesRefuseMetadataAndCaseClashes(t *testing.T) {
	st, _ := newBoundStore(t)
	for _, name := range []string{"META.JSON", "Meta.Json"} {
		if err := st.WriteFile("web", name, "{}"); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := st.WriteFile("web", "nginx.conf", "a"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"NGINX.conf", "Compose.pkl"} {
		if err := st.WriteFile("web", name, "x"); err == nil || !strings.Contains(err.Error(), "case") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A Git stack's folder is a checkout: the editor still writes Pkl files only.
func TestGitStackLeavesWhatItDidNotMake(t *testing.T) {
	dir := t.TempDir()
	st, err := testutil.NewFSStore(dir)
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
	if _, err := st.CreateFromGit("repo", "", "repo", &store.GitSource{URL: "https://example.invalid/repo.git"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "data.db"), []byte("rows"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteFile("repo", "data.db", "x"); err == nil {
		t.Error("a file the editor did not make was written over")
	}
	if err := st.DeleteFile("repo", "data.db"); err == nil {
		t.Error("a file the editor did not make was deleted")
	}
	if err := st.WriteFile("repo", "conf/nginx.conf", "x"); err != nil {
		t.Error(err)
	}
}

// What a deploy sends is what capture keeps: the top-level files the stack keeps
// and every Pkl module below, never data a container made.
func TestWorkspaceSourceFilesIncludeNestedModules(t *testing.T) {
	st, folder := newBoundStore(t)
	for p, c := range map[string]string{"lib/x.pkl": "x = 1\n", "lib/sub/PklProject": "p\n", "data/blob.bin": "b"} {
		if err := os.MkdirAll(filepath.Join(folder, filepath.Dir(p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, p), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.WriteFile("web", "nginx.conf", "server {}\n"); err != nil {
		t.Fatal(err)
	}
	files, err := st.SourceFiles("web")
	slices.Sort(files)
	if want := []string{"compose.pkl", "lib/sub/PklProject", "lib/x.pkl", "nginx.conf"}; err != nil || !slices.Equal(files, want) {
		t.Fatalf("source files = %v, %v", files, err)
	}
	if got, err := st.ReadSourceFile("web", "lib/x.pkl"); err != nil || got != "x = 1\n" {
		t.Fatalf("read: %q %v", got, err)
	}
	for _, bad := range []string{"lib/../compose.pkl", "lib/.x.pkl", "data/blob.bin", "/etc/passwd", "lib//x.pkl"} {
		if _, err := st.ReadSourceFile("web", bad); err == nil {
			t.Errorf("%q was read", bad)
		}
	}
}

// A folder with more entries than can be searched is data when no module was
// found in it, and is said so; one that held a module is an error, as an upload
// that might lack a module is not sent. Other folders are searched all the same.
func TestWorkspaceSourceFilesBoundEachFolderOnItsOwn(t *testing.T) {
	st, folder := newBoundStore(t)
	fill := func(dir string, n int) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for i := range n {
			if err := os.WriteFile(filepath.Join(dir, "f"+strconv.Itoa(i)), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	fill(filepath.Join(folder, "data"), 10100)
	if err := os.MkdirAll(filepath.Join(folder, "lib"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "lib", "x.pkl"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	files, notes, err := st.SourceReport("web")
	slices.Sort(files)
	if err != nil || !slices.Equal(files, []string{"compose.pkl", "lib/x.pkl"}) || len(notes) != 1 || !strings.Contains(notes[0], "data/ was not searched for modules: more than 10000 entries") {
		t.Fatalf("files = %v, notes = %v, err = %v", files, notes, err)
	}
	// A module in the folder before the bound is hit makes it an error.
	if err := os.WriteFile(filepath.Join(folder, "data", "a.pkl"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SourceReport("web"); !errors.Is(err, store.ErrTooManyEntries) || !strings.Contains(err.Error(), "data/") {
		t.Fatalf("err = %v", err)
	}
}

// A module where the upload does not look is an error naming it, not a file that
// is left out: under a folder whose name is not a plain name, or too deep.
func TestWorkspaceSourceFilesRefuseAModuleTheUploadWouldNotFind(t *testing.T) {
	for name, rel := range map[string]string{
		"a folder that is not a plain name": "_lib/x.pkl",
		"a hidden folder":                   "lib/.hid/x.pkl",
		"a module that is not a plain name": "lib/_x.pkl",
		"too deep":                          "a/b/c/d/e/f/g/h/i/j/k/l/m/n/o/p/q/x.pkl",
	} {
		t.Run(name, func(t *testing.T) {
			st, folder := newBoundStore(t)
			p := filepath.Join(folder, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := st.SourceFiles("web"); err == nil || !strings.Contains(err.Error(), path.Base(rel)) {
				t.Fatalf("SourceFiles = %v", err)
			}
		})
	}
	// Data that holds no module is not an error, whatever its names.
	st, folder := newBoundStore(t)
	if err := os.MkdirAll(filepath.Join(folder, "_data", ".x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "_data", ".x", "blob"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SourceFiles("web"); err != nil {
		t.Fatalf("data: %v", err)
	}
}
