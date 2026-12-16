package backup

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/snapshothistory"
	"github.com/umayr/brine/internal/store"
)

// The archive is bound to its path; a restored copy must still authenticate.
func TestSourceHistorySnapshotAuthenticatesRestoredObjects(t *testing.T) {
	home, err := os.UserHomeDir()
	must(t, err)
	home, err = filepath.EvalSymlinks(home)
	must(t, err)
	root, err := os.MkdirTemp(home, ".brine-backup-history-")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	data, archiveDir, keys := filepath.Join(root, "data"), filepath.Join(root, "archive"), filepath.Join(root, "keys")
	for _, dir := range []string{data, archiveDir, keys} {
		must(t, os.Mkdir(dir, 0700))
	}
	keyFile := filepath.Join(keys, "source.key")
	must(t, os.WriteFile(keyFile, make([]byte, 32), 0600))
	_, err = store.NewFSStore(data)
	must(t, err)
	must(t, snapshothistory.InitializeSourceArchive(archiveDir, keyFile, data))

	src := Source{
		Dirs: []Dir{{Role: "data", Path: data}, {Role: "source-history", Path: archiveDir}},
		Keys: []Key{{Name: "source history key", Path: keyFile}},
		Inventory: func(ctx context.Context, m Manifest, target string) (Inventory, error) {
			return Load(ctx, m, target, Keys{SourceHistory: keyFile})
		},
	}
	// The running service holds the archive's exclusive lock during capture.
	archive, err := snapshothistory.OpenSourceArchive(archiveDir, keyFile, data, snapshothistory.SourceArchiveLimits{})
	must(t, err)
	defer archive.Close()
	_, err = archive.PutChain(context.Background(), strings.Repeat("ab", 32), nil, []snapshothistory.SourceRevision{{Actor: "owner", Entrypoint: "compose.pkl", Created: time.Now().UTC(), Files: map[string][]byte{"compose.pkl": []byte("synthetic-source-sentinel")}}})
	must(t, err)
	destination := filepath.Join(root, "backups")
	name, err := Take(context.Background(), destination, src)
	must(t, err)
	manifest, err := Verify(filepath.Join(destination, name))
	must(t, err)
	if !slices.Equal(manifest.Inventory["source history objects"], []string{"1"}) {
		t.Fatal(manifest.Inventory)
	}
	// A wrong key must not be reported as recovered history.
	wrong := filepath.Join(keys, "wrong.key")
	must(t, os.WriteFile(wrong, []byte(strings.Repeat("w", 32)), 0600))
	err = Drill(context.Background(), filepath.Join(destination, name), filepath.Join(root, "drill"), Keys{SourceHistory: wrong}, io.Discard)
	if err == nil {
		t.Fatal("drill accepted the wrong key")
	}
}
