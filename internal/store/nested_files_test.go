package store_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/store"
)

func TestWorkspaceStackKeepsANestedConfig(t *testing.T) {
	st, folder := newBoundStore(t)
	if err := st.WriteFile("web", "conf/nginx.conf", "server {}\n"); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteFile("web", "conf/sites/default.conf", "listen 80;\n"); err != nil {
		t.Fatal(err)
	}
	if s, _ := st.Get("web"); !slices.Equal(s.SourceFiles, []string{"conf/nginx.conf", "conf/sites/default.conf"}) {
		t.Fatalf("recorded: %v", s.SourceFiles)
	}
	for rel, want := range map[string]string{"conf/nginx.conf": "server {}\n", "conf/sites/default.conf": "listen 80;\n"} {
		if got, err := st.ReadFile("web", rel); err != nil || got != want {
			t.Fatalf("read %s: %q %v", rel, got, err)
		}
		if got, err := st.ReadSourceFile("web", rel); err != nil || got != want {
			t.Fatalf("read source %s: %q %v", rel, got, err)
		}
		if info, err := os.Stat(filepath.Join(folder, rel)); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("stat %s: %v %v", rel, info, err)
		}
	}
	if info, err := os.Stat(filepath.Join(folder, "conf", "sites")); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("a made folder: %v %v", info, err)
	}
	for _, list := range []func(store.StackID) ([]string, error){st.Files, st.SourceFiles} {
		files, err := list("web")
		if err != nil || !slices.Contains(files, "conf/nginx.conf") || !slices.Contains(files, "conf/sites/default.conf") {
			t.Fatalf("listed: %v %v", files, err)
		}
	}
	// An overwrite keeps one record.
	if err := st.WriteFile("web", "conf/nginx.conf", "server { }\n"); err != nil {
		t.Fatal(err)
	}
	if s, _ := st.Get("web"); len(s.SourceFiles) != 2 {
		t.Fatalf("recorded twice: %v", s.SourceFiles)
	}
	// Deleting leaves the folders, empty or not: one may be a folder a container binds.
	if err := st.DeleteFile("web", "conf/sites/default.conf"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(folder, "conf", "sites")); err != nil || !info.IsDir() {
		t.Fatalf("an emptied folder was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(folder, "conf", "nginx.conf")); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteFile("web", "conf/nginx.conf"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(folder, "conf")); err != nil || !info.IsDir() {
		t.Fatalf("an emptied folder was removed: %v", err)
	}
	if files, _ := st.Files("web"); slices.Contains(files, "conf") || len(files) != 1 {
		t.Fatalf("an empty folder is listed: %v", files)
	}
	if s, _ := st.Get("web"); len(s.SourceFiles) != 0 {
		t.Fatalf("still recorded: %v", s.SourceFiles)
	}
}

func TestNestedPathsAreRefused(t *testing.T) {
	st, folder := newBoundStore(t)
	deep := strings.Repeat("d/", 7) + "x.conf" // 8 components is the most
	if err := st.WriteFile("web", deep, "x"); err != nil {
		t.Fatalf("8 components: %v", err)
	}
	for _, bad := range []string{
		"../x.conf", "conf/../x.conf", "conf/./x.conf", "/etc/x.conf", "conf//x.conf", "conf/", "conf\\x.conf",
		".hidden/x.conf", "conf/.x.conf", "conf/x.pkl", "conf/PklProject", "conf/x.conf.", "meta.json",
		strings.Repeat("d/", 8) + "x.conf", strings.Repeat("d", 200) + "/" + strings.Repeat("e", 100) + ".conf",
	} {
		if err := st.WriteFile("web", bad, "x"); err == nil {
			t.Errorf("%q was written", bad)
		}
	}
	// meta.json is reserved at the top only.
	if err := st.WriteFile("web", "conf/meta.json", "{}"); err != nil {
		t.Errorf("a nested meta.json: %v", err)
	}
	if _, err := os.Stat(filepath.Join(folder, "..", "x.conf")); err == nil {
		t.Error("something was written outside the stack")
	}
}

func TestNestedWritesNeverFollowOrTouchWhatBrineDoesNotKeep(t *testing.T) {
	st, folder := newBoundStore(t)
	outside := t.TempDir()
	// A link where a folder is wanted leads nowhere.
	if err := os.Symlink(outside, filepath.Join(folder, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteFile("web", "linked/x.conf", "x"); err == nil {
		t.Error("wrote through a link")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("a file reached outside the stack: %v", entries)
	}
	// A folder a container made may hold the stack's file, but a file the
	// container wrote there is left alone.
	if err := os.MkdirAll(filepath.Join(folder, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "data", "acme.json"), []byte("c"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteFile("web", "data/acme.json", "x"); err == nil {
		t.Error("a container's file was written over")
	}
	if err := st.DeleteFile("web", "data/acme.json"); err == nil {
		t.Error("a container's file was deleted")
	}
	if _, err := st.ReadFile("web", "data/acme.json"); err == nil {
		t.Error("a container's file was read as the stack's")
	}
	if got, _ := os.ReadFile(filepath.Join(folder, "data", "acme.json")); string(got) != "c" {
		t.Fatalf("changed: %q", got)
	}
	if err := st.WriteFile("web", "data/app.conf", "x"); err != nil {
		t.Fatalf("beside a container's file: %v", err)
	}
	if err := st.DeleteFile("web", "data/app.conf"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(folder, "data", "acme.json")); err != nil {
		t.Fatalf("the folder with data was removed: %v", err)
	}
	// A file where a folder is wanted, a folder where a file is, and a spelling
	// that differs only in case, at any level.
	if err := os.WriteFile(filepath.Join(folder, "plain"), []byte("c"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(folder, "Case", "Sub", "dir.conf"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"plain/x.conf", "case/x.conf", "Case/sub/x.conf", "Case/Sub/DIR.conf", "Case/Sub/dir.conf"} {
		if err := st.WriteFile("web", bad, "x"); err == nil {
			t.Errorf("%q was written", bad)
		}
	}
}

func TestNestedFilesCountTowardsTheLimits(t *testing.T) {
	st, _ := newBoundStore(t)
	for i := range 127 {
		if err := st.WriteFile("web", "d/"+strings.Repeat("a", 1)+string(rune('a'+i%26))+string(rune('a'+i/26))+".conf", "x"); err != nil {
			t.Fatalf("file %d: %v", i, err)
		}
	}
	if err := st.WriteFile("web", "d/one-too-many.conf", "x"); err == nil {
		t.Error("a 129th file was kept")
	}
	st2, _ := newBoundStore(t)
	if err := st2.WriteFile("web", "d/big.conf", strings.Repeat("x", 4<<20-100)); err != nil {
		t.Fatal(err)
	}
	if err := st2.WriteFile("web", "top.conf", strings.Repeat("x", 4<<20)); err == nil {
		t.Error("the size limit ignored a nested file")
	}
}

// A kept nested file that is gone is an error for a deploy, as a top-level one
// is, and is left out of the editor's list.
func TestAMissingNestedFileIsAnErrorForADeploy(t *testing.T) {
	st, folder := newBoundStore(t)
	if err := st.WriteFile("web", "conf/nginx.conf", "x"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(folder, "conf", "nginx.conf")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SourceFiles("web"); err == nil || !strings.Contains(err.Error(), "conf/nginx.conf") {
		t.Fatalf("a deploy without the file: %v", err)
	}
	if files, _ := st.Files("web"); slices.Contains(files, "conf/nginx.conf") {
		t.Fatalf("listed: %v", files)
	}
	// It can be written again, and deleted once it is gone.
	if err := st.WriteFile("web", "conf/nginx.conf", "y"); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(folder, "conf")); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteFile("web", "conf/nginx.conf"); err != nil {
		t.Fatalf("forgetting a file whose folder is gone: %v", err)
	}
}

// A folder swapped for a link to somewhere else after a file was kept in it
// leads nowhere: nothing is read, written, listed or sent through it, and what
// is outside is left as it was.
func TestASwappedFolderIsNeverFollowed(t *testing.T) {
	st, folder := newBoundStore(t)
	if err := st.WriteFile("web", "conf/sub/a.conf", "mine"); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(outside, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	theirs := filepath.Join(outside, "sub", "a.conf")
	if err := os.WriteFile(theirs, []byte("theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(folder, "conf")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(folder, "conf")); err != nil {
		t.Fatal(err)
	}
	if got, err := st.ReadFile("web", "conf/sub/a.conf"); err == nil {
		t.Errorf("read through the link: %q", got)
	}
	if got, err := st.ReadSourceFile("web", "conf/sub/a.conf"); err == nil {
		t.Errorf("read for a deploy through the link: %q", got)
	}
	if err := st.WriteFile("web", "conf/sub/a.conf", "changed"); err == nil {
		t.Error("wrote through the link")
	}
	if err := st.WriteFile("web", "conf/sub/b.conf", "new"); err == nil {
		t.Error("created a file through the link")
	}
	if err := st.DeleteFile("web", "conf/sub/a.conf"); err == nil {
		t.Error("deleted through the link")
	}
	if files, _ := st.Files("web"); slices.Contains(files, "conf/sub/a.conf") {
		t.Errorf("listed through the link: %v", files)
	}
	if files, err := st.SourceFiles("web"); err == nil {
		t.Errorf("a deploy listed through the link: %v", files)
	}
	if got, err := os.ReadFile(theirs); err != nil || string(got) != "theirs" {
		t.Fatalf("the outside file: %q %v", got, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(outside, "sub")); len(entries) != 1 {
		t.Fatalf("the outside folder changed: %v", entries)
	}
}
