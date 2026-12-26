//go:build linux || darwin

package coordination

import (
	"os"
	"path/filepath"
	"testing"
)

// btrfs lists only what existed when a descriptor was opened. A descriptor
// already read to its end shows the same staleness on any filesystem, so this
// fails if the bootstrap scan reads through the one it was given.
func TestBootstrapScanUsesItsOwnDescriptor(t *testing.T) {
	t.Parallel()
	path := t.TempDir()
	dir, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	dir.ReadDir(-1)
	if err := os.WriteFile(filepath.Join(path, "bootstrap.lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if !onlyEntry(dir, "bootstrap.lock") {
		t.Fatal("did not see the entry created after the descriptor was opened")
	}
	if err := os.WriteFile(filepath.Join(path, "record.json"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if onlyEntry(dir, "bootstrap.lock") {
		t.Fatal("accepted a populated folder")
	}
}
