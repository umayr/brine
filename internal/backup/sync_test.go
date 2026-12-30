package backup

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/durable"
)

// recordSyncs lists what is waited for, in order, as paths below root.
func recordSyncs(t *testing.T, root string) *[]string {
	t.Helper()
	var synced []string
	t.Cleanup(func() { syncFile = durable.Sync })
	syncFile = func(f *os.File) error {
		rel, err := filepath.Rel(root, f.Name())
		if err != nil {
			return err
		}
		synced = append(synced, filepath.ToSlash(rel))
		return durable.Sync(f)
	}
	return &synced
}

// below lists the files, or the folders, of a tree in the order they are walked.
func below(t *testing.T, root string, dirs bool) []string {
	t.Helper()
	var paths []string
	must(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() == dirs && (dirs || d.Type().IsRegular()) {
			rel, _ := filepath.Rel(root, path)
			paths = append(paths, filepath.ToSlash(rel))
		}
		return err
	}))
	return paths
}

func prefixed(prefix string, paths []string) []string {
	var out []string
	for _, p := range paths {
		out = append(out, filepath.ToSlash(filepath.Join(prefix, p)))
	}
	return out
}

// A snapshot is on the disk before it is published: each of its files, then the
// manifest, then its folders, then the folder that names it. The copy that only
// checks it is removed again, so nothing waits for that one.
func TestOnlyTheCheckCopyIsNotWaitedFor(t *testing.T) {
	src, root := fixture(t)
	destination := filepath.Join(root, "backups")
	synced := recordSyncs(t, destination)
	var staging string
	src.Inventory = func(_ context.Context, _ Manifest, check string) (Inventory, error) {
		staging = strings.TrimSuffix(filepath.Base(check), "-check")
		return Inventory{}, nil
	}
	name, err := Take(context.Background(), destination, src)
	must(t, err)
	snapshot := filepath.Join(destination, name)

	// The files are copied in walk order, which is the order below lists them.
	want := prefixed(staging+"/"+filesName, below(t, filepath.Join(snapshot, filesName), false))
	want = append(want, staging+"/"+manifestName)
	want = append(want, prefixed(staging, below(t, snapshot, true))...)
	want = append(want, ".")
	if !slices.Equal(*synced, want) {
		t.Fatalf("synced\n%q\nwant\n%q", *synced, want)
	}

	// A real restore waits for every file it writes.
	target := filepath.Join(root, "restored")
	*synced = nil
	restored := recordSyncs(t, target)
	_, _, err = Restore(snapshot, target)
	must(t, err)
	if want := below(t, target, false); len(want) == 0 || !slices.Equal(*restored, want) {
		t.Fatalf("restore synced\n%q\nwant\n%q", *restored, want)
	}
}

// A file that cannot be put on the disk fails the snapshot and the restore.
func TestAFailedSyncFailsTheSnapshotAndTheRestore(t *testing.T) {
	src, root := fixture(t)
	destination := filepath.Join(root, "backups")
	name, err := Take(context.Background(), destination, src)
	must(t, err)
	t.Cleanup(func() { syncFile = durable.Sync })
	syncFile = func(*os.File) error { return errors.New("injected sync failure") }
	if _, err := Take(context.Background(), destination, src); err == nil {
		t.Fatal("an unsynced snapshot was taken")
	}
	if got := published(t, destination); !slices.Equal(got, []string{name}) {
		t.Fatal("published", got)
	}
	if _, _, err := Restore(filepath.Join(destination, name), filepath.Join(root, "restored")); err == nil {
		t.Fatal("an unsynced restore succeeded")
	}
}

// A copy that went wrong is found before the snapshot counts.
func TestACorruptSnapshotIsNeverPublished(t *testing.T) {
	for name, damage := range map[string]func(string) error{
		"changed":   func(path string) error { return os.WriteFile(path, []byte("two"), 0600) },
		"cut short": func(path string) error { return os.Truncate(path, 1) },
		"missing":   os.Remove,
	} {
		t.Run(name, func(t *testing.T) {
			src, root := fixture(t)
			destination := filepath.Join(root, "backups")
			src.copied = func(copied string) error {
				if copied != "data/stacks/demo/compose.pkl" {
					return nil
				}
				staged, err := filepath.Glob(filepath.Join(destination, ".partial-*", filesName, copied))
				if err != nil || len(staged) != 1 {
					return errors.New("staged file not found")
				}
				return damage(staged[0])
			}
			_, err := Take(context.Background(), destination, src)
			if err == nil || !strings.Contains(err.Error(), "cannot restore data/stacks/demo/compose.pkl") {
				t.Fatal("corrupt snapshot accepted", err)
			}
			if entries, err := os.ReadDir(destination); err != nil || len(entries) != 0 {
				t.Fatal("left behind", entries, err)
			}
		})
	}
}
