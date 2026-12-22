//go:build linux || darwin

package projectsnapshot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestJournalRegistry(t *testing.T) {
	ctx, root, journal := context.Background(), admissionRoot(t), t.TempDir()
	held := stageForReclaim(t, root)
	for range 2 {
		if err := RegisterJournal(ctx, root, journal); err != nil {
			t.Fatal(err)
		}
	}
	// A receiver accepts the registry and does not count it.
	fresh := stageForReclaim(t, root)

	var named []string
	m := reclaimRequest(root, held)
	m.Reclaim = false
	m.References = func(_ context.Context, journals []string) References {
		named = journals
		return References{Stages: map[string][]string{held: {"test"}}}
	}
	report, err := Maintain(ctx, m)
	if err != nil || len(report.Trees) != 2 || !slices.Equal(named, []string{journal}) {
		t.Fatal(report, named, err)
	}

	refused := errors.New("journal still exists")
	if err := ForgetJournal(ctx, root, journal, func() error { return refused }); !errors.Is(err, refused) {
		t.Fatal("forgot a journal that is still there", err)
	}
	if err := ForgetJournal(ctx, root, t.TempDir(), func() error { return nil }); err == nil {
		t.Fatal("forgot a journal that was never registered")
	}
	if err := RegisterJournal(ctx, root, "relative"); err == nil {
		t.Fatal("registered a relative directory")
	}
	if err := ForgetJournal(ctx, root, journal, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	named = nil
	if _, err := Maintain(ctx, m); err != nil || len(named) != 0 {
		t.Fatal(named, err)
	}
	assertAdmissionNames(t, root, registryName, "snapshot-"+held, "snapshot-"+fresh)
}

func TestUnsafeJournalRegistryFailsClosed(t *testing.T) {
	ctx := context.Background()
	for name, arrange := range map[string]func(path string) error{
		"corrupt":        func(path string) error { return os.WriteFile(path, []byte("{"), 0600) },
		"newer version":  func(path string) error { return os.WriteFile(path, []byte(`{"version":2,"journals":[]}`), 0600) },
		"world readable": func(path string) error { return os.WriteFile(path, []byte(`{"version":1,"journals":[]}`), 0644) },
		"symlink":        func(path string) error { return os.Symlink(path+"-elsewhere", path) },
	} {
		t.Run(name, func(t *testing.T) {
			root := admissionRoot(t)
			stageForReclaim(t, root)
			if err := arrange(filepath.Join(root, registryName)); err != nil {
				t.Fatal(err)
			}
			if err := RegisterJournal(ctx, root, t.TempDir()); err == nil {
				t.Fatal("registered into an unsafe registry")
			}
			if usage, err := Maintain(ctx, reclaimRequest(root)); err == nil || slices.ContainsFunc(usage.Trees, func(tree Tree) bool { return tree.Reclaimed }) {
				t.Fatal("reclaimed with an unsafe registry", err)
			}
		})
	}
}
