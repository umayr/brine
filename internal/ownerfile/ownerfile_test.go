package ownerfile

import (
	"os"
	"path/filepath"
	"testing"
)

// The new file is the owner's alone, whatever was there, and a save that fails
// leaves nothing beside it.
func TestReplace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "list.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Replace(path, []byte("new")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if data, _ := os.ReadFile(path); err != nil || string(data) != "new" || info.Mode() != 0o600 {
		t.Fatalf("%q, %v, %v", data, info, err)
	}
	folder := filepath.Join(filepath.Dir(path), "folder")
	if err := os.MkdirAll(filepath.Join(folder, "file"), 0o700); err != nil {
		t.Fatal(err)
	}
	if Replace(folder, nil) == nil {
		t.Fatal("a folder was replaced")
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 2 {
		t.Fatalf("left behind: %v", entries)
	}
}
