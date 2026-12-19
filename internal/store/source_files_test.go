package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Files leaves out what it cannot open, for listing; SourceFiles, which a
// deploy sends, refuses it, naming the file and not where a link points.
func TestSourceFilesRefusesWhatFilesLeavesOut(t *testing.T) {
	for _, kind := range []string{"link", "unreadable"} {
		t.Run(kind, func(t *testing.T) {
			data := t.TempDir()
			st, err := NewFSStore(data)
			if err != nil {
				t.Fatal(err)
			}
			stack, err := st.Create("demo", "config {}")
			if err != nil {
				t.Fatal(err)
			}
			if err = st.WriteFile("demo", "extra.pkl", "x = 1"); err != nil {
				t.Fatal(err)
			}
			bad := filepath.Join(filepath.Dir(stack.PklPath), "bad.pkl")
			if kind == "link" {
				outside := filepath.Join(t.TempDir(), "outside-synthetic")
				if err = os.WriteFile(outside, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
				err = os.Symlink(outside, bad)
			} else {
				if os.Geteuid() == 0 {
					t.Skip("root reads everything")
				}
				err = os.WriteFile(bad, []byte("x"), 0)
			}
			if err != nil {
				t.Fatal(err)
			}
			names, err := st.Files("demo")
			if err != nil || strings.Contains(strings.Join(names, ","), "bad.pkl") || len(names) != 2 {
				t.Fatalf("Files: %v %v", names, err)
			}
			if _, err = st.SourceFiles("demo"); err == nil || !strings.Contains(err.Error(), "bad.pkl") || strings.Contains(err.Error(), "synthetic") || strings.Contains(err.Error(), data) {
				t.Fatalf("SourceFiles: %v", err)
			}
			if err = os.Remove(bad); err != nil {
				t.Fatal(err)
			}
			if names, err = st.SourceFiles("demo"); err != nil || len(names) != 2 {
				t.Fatalf("SourceFiles after repair: %v %v", names, err)
			}
		})
	}
}
