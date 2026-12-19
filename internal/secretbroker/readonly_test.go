package secretbroker

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// A read-only open reads the registrations a read-write one wrote, writes
// nothing, and leaves no file behind.
func TestOpenReadOnlyReadsAndWritesNothing(t *testing.T) {
	path := statePath(t)
	rw := provisionStore(t, path)
	if err := rw.Register(demoScope(), "operator"); err != nil {
		t.Fatal(err)
	}
	before := treeOf(t, filepath.Dir(path))
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	protected, err := ro.StackProtected(demoScope().StackName)
	if err != nil || !protected {
		t.Fatalf("protected %v, %v", protected, err)
	}
	if scopes, err := ro.ScopesForStack(demoScope().StackName); err != nil || len(scopes) != 1 {
		t.Fatalf("scopes %v, %v", scopes, err)
	}
	if err := ro.Register(demoScope(), "operator"); err == nil {
		t.Fatal("a read-only store wrote")
	}
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
	if after := treeOf(t, filepath.Dir(path)); after != before {
		t.Fatalf("files changed:\n%s\n%s", before, after)
	}
}

func treeOf(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString(e.Name() + " " + info.Mode().String() + " " + info.ModTime().String() + " " + strconv.FormatInt(info.Size(), 10) + "\n")
	}
	return b.String()
}
