package store

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A new plain file is recorded before it is made, so a failed metadata write
// leaves no file that Brine would then refuse to touch.
func TestWorkspaceWriteRecordsANewFileBeforeMakingIt(t *testing.T) {
	st, err := newNameStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("web", "x"); err != nil {
		t.Fatal(err)
	}
	metaWriteFault = func(*Stack) error { return errors.New("disk full") }
	err = st.WriteFile("web", "nginx.conf", "server {}\n")
	metaWriteFault = nil
	if err == nil {
		t.Fatal("a failed metadata write was reported as saved")
	}
	if _, e := os.Lstat(filepath.Join(st.stackDir("web"), "nginx.conf")); !errors.Is(e, os.ErrNotExist) {
		t.Fatalf("a file was made without its record: %v", e)
	}
	if s, _ := st.Get("web"); len(s.SourceFiles) != 0 {
		t.Fatalf("record = %v", s.SourceFiles)
	}
	if err := st.WriteFile("web", "nginx.conf", "server {}\n"); err != nil {
		t.Fatalf("written again: %v", err)
	}
}

// A kept file that is gone, or is a folder now, is a source that cannot be sent,
// not a file a deploy quietly lacks; it can be written again or forgotten.
func TestWorkspaceKeptFileThatIsMissingOrAFolderIsNotLeftOut(t *testing.T) {
	st, err := newNameStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("web", "x"); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteFile("web", "nginx.conf", "a"); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(st.stackDir("web"), "nginx.conf")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SourceFiles("web"); err == nil || !strings.Contains(err.Error(), "nginx.conf is recorded") || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("missing: %v", err)
	}
	if files, err := st.Files("web"); err != nil || slices.Contains(files, "nginx.conf") {
		t.Fatalf("the editor list = %v, %v", files, err)
	}
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SourceFiles("web"); err == nil || !strings.Contains(err.Error(), "is a folder") {
		t.Fatalf("folder: %v", err)
	}
	if err := st.WriteFile("web", "nginx.conf", "b"); err == nil {
		t.Error("a folder was written over")
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteFile("web", "nginx.conf"); err != nil {
		t.Fatalf("forgetting a missing file: %v", err)
	}
	if files, err := st.SourceFiles("web"); err != nil || len(files) != 1 {
		t.Fatalf("after forgetting: %v, %v", files, err)
	}
}
