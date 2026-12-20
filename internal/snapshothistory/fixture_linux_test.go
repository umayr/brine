//go:build linux

package snapshothistory

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

var fixtureHome = regexp.MustCompile(`^/brine-go-test-home\.[A-Za-z0-9]{8}$`)

// fixture makes the private archive, key and workspace folders the archive
// requires, under the CI-generated private HOME. The archive is not set up.
func fixture(t testing.TB, maxBytes int64, maxOps int) Options {
	t.Helper()
	home := os.Getenv("HOME")
	if !fixtureHome.MatchString(home) {
		if os.Getenv("GITHUB_ACTIONS") != "" || os.Getenv("CI") != "" {
			t.Fatal("archive tests require the CI-generated private HOME directly under /")
		}
		t.Skip("private Linux archive fixture unavailable; use bash scripts/ci-test-go.sh on a disposable Linux runner")
	}
	dir, err := openPrivateDirectory(home)
	if err != nil {
		t.Fatal("CI fixture HOME is not private and trusted")
	}
	if err := dir.Close(); err != nil {
		t.Fatal(err)
	}
	base, err := os.MkdirTemp(home, "snapshothistory-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(base); err != nil {
			t.Error(err)
		}
	})
	archive, keyDir, workspace := filepath.Join(base, "archive"), filepath.Join(base, "key"), filepath.Join(base, "workspace")
	for _, dir := range []string{archive, keyDir, workspace} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	key := bytes.Repeat([]byte{0x6a}, 32)
	if err := os.WriteFile(filepath.Join(keyDir, "archive.key"), key, 0600); err != nil {
		t.Fatal(err)
	}
	var storeID [32]byte
	copy(storeID[:], []byte("synthetic-store-identity-v1-00000"))
	return Options{ArchiveDir: archive, KeyFile: filepath.Join(keyDir, "archive.key"), WorkspaceDir: workspace, StoreID: storeID, MaxBytes: maxBytes, MaxOperations: maxOps}
}
