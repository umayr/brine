//go:build linux || darwin

package projectsnapshot

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func reclaimRequest(root string, held ...string) Maintenance {
	refs := map[string][]string{}
	for _, id := range held {
		refs[id] = []string{"test"}
	}
	return Maintenance{Root: root, MinAge: time.Hour, Reclaim: true, References: func(context.Context, []string) References {
		return References{Stages: refs}
	}}
}

var reclaimSnapshot = Snapshot{"main.pkl", []Entry{entry("main.pkl", "data"), entry("nested/deep/value.pkl", "more")}}

func stageForReclaim(t *testing.T, root string) string {
	t.Helper()
	path, err := Receive(context.Background(), root, reclaimSnapshot, MaximumLimits())
	if err != nil {
		t.Fatal(err)
	}
	ageTree(t, path)
	return strings.TrimPrefix(filepath.Base(path), "snapshot-")
}

func ageTree(t *testing.T, path string) {
	t.Helper()
	old := time.Now().Add(-48 * time.Hour)
	if err := filepath.WalkDir(path, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(p, old, old)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReclaimRemovesOnlyOldUnreferencedTrees(t *testing.T) {
	root := admissionRoot(t)
	held, gone := stageForReclaim(t, root), stageForReclaim(t, root)
	recent, err := Receive(context.Background(), root, reclaimSnapshot, MaximumLimits())
	if err != nil {
		t.Fatal(err)
	}
	// A crash leaves an incomplete tree, which no receiver still owns.
	crashed := ".in-progress-" + strings.Repeat("a", 32)
	if err := os.Mkdir(filepath.Join(root, crashed), 0700); err != nil {
		t.Fatal(err)
	}
	ageTree(t, filepath.Join(root, crashed))

	m := reclaimRequest(root, held)
	m.Reclaim = false
	report, err := Maintain(context.Background(), m)
	if err != nil || len(report.Trees) != 4 || len(report.Blocked) != 0 {
		t.Fatalf("report: %+v, %v", report, err)
	}
	for _, tree := range report.Trees {
		if want := tree.ID == gone || tree.State == "incomplete"; tree.Reclaimable != want || tree.Reclaimed {
			t.Fatalf("reported %+v", tree)
		}
		if tree.ID == held && (tree.Bytes != 8 || tree.Inodes != 5 || !slices.Equal(tree.References, []string{"test"})) {
			t.Fatalf("usage: %+v", tree)
		}
	}
	assertAdmissionNames(t, root, "snapshot-"+held, "snapshot-"+gone, filepath.Base(recent), crashed)

	if _, err := Maintain(context.Background(), reclaimRequest(root, held)); err != nil {
		t.Fatal(err)
	}
	assertAdmissionNames(t, root, "snapshot-"+held, filepath.Base(recent))
}

func TestReclaimFailsClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		arrange func(t *testing.T, root string, m *Maintenance)
		want    error
	}{
		"uncertain references": {func(_ *testing.T, _ string, m *Maintenance) {
			m.References = func(context.Context, []string) References { return References{Blocked: []string{"journal unreadable"}} }
		}, ErrReclaimBlocked},
		"referenced tree missing": {func(_ *testing.T, root string, m *Maintenance) {
			*m = reclaimRequest(root, strings.Repeat("f", 32))
		}, ErrReclaimBlocked},
		"unexpected root entry": {func(t *testing.T, root string, _ *Maintenance) {
			if err := os.Mkdir(filepath.Join(root, "unexpected"), 0700); err != nil {
				t.Fatal(err)
			}
		}, ErrStagingInventory},
		"symlink in a tree": {func(t *testing.T, root string, _ *Maintenance) {
			tree := filepath.Join(root, "snapshot-"+strings.Repeat("e", 32))
			if err := errors.Join(os.Mkdir(tree, 0700), os.Symlink(t.TempDir(), filepath.Join(tree, "link"))); err != nil {
				t.Fatal(err)
			}
		}, ErrStagingInventory},
		"unreadable catalog": {func(t *testing.T, _ string, m *Maintenance) {
			m.Catalog = filepath.Join(t.TempDir(), "absent")
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			root := admissionRoot(t)
			id := stageForReclaim(t, root)
			m := reclaimRequest(root)
			tc.arrange(t, root, &m)
			usage, err := Maintain(context.Background(), m)
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("got %v", err)
			}
			for _, tree := range usage.Trees {
				if tree.Reclaimable || tree.Reclaimed {
					t.Fatalf("blocked tree: %+v", tree)
				}
			}
			if _, err := os.Stat(filepath.Join(root, "snapshot-"+id, "main.pkl")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReclaimAndAdmissionShareOneLock(t *testing.T) {
	ctx := context.Background()
	t.Run("admission during reclamation", func(t *testing.T) {
		root := admissionRoot(t)
		stageForReclaim(t, root)
		m := reclaimRequest(root)
		calls := 0
		m.checkpoint = func(string) error {
			calls++
			if p, err := Receive(ctx, root, reclaimSnapshot, MaximumLimits()); p != "" || !errors.Is(err, ErrStagingBusy) {
				t.Errorf("receiver ran during reclamation: %q, %v", p, err)
			}
			return nil
		}
		if _, err := Maintain(ctx, m); err != nil || calls == 0 {
			t.Fatal(calls, err)
		}
		assertAdmissionNames(t, root)
	})
	t.Run("reclamation during admission", func(t *testing.T) {
		root := admissionRoot(t)
		old := stageForReclaim(t, root)
		budget := admissionBudget{bytes: 1 << 20, stages: 8}
		p, err := receiveForAdmission(ctx, root, reclaimSnapshot, budget, func(fromfd int, from string, tofd int, to string) error {
			m := reclaimRequest(root)
			m.References = func(context.Context, []string) References {
				t.Error("references read without the lock")
				return References{}
			}
			if _, err := Maintain(ctx, m); !errors.Is(err, ErrStagingBusy) {
				t.Errorf("reclaimed during admission: %v", err)
			}
			assertAdmissionNames(t, root, from, "snapshot-"+old)
			return renameNoReplace(fromfd, from, tofd, to)
		})
		if err != nil {
			t.Fatal(err)
		}
		assertAdmissionNames(t, root, filepath.Base(p), "snapshot-"+old)
	})
	t.Run("contending", func(t *testing.T) {
		root := admissionRoot(t)
		for range 8 {
			stageForReclaim(t, root)
		}
		var wg sync.WaitGroup
		var admitted []string
		wg.Go(func() {
			for len(admitted) < 16 {
				p, err := Receive(ctx, root, reclaimSnapshot, MaximumLimits())
				if err == nil {
					admitted = append(admitted, filepath.Base(p))
				} else if !errors.Is(err, ErrStagingBusy) {
					t.Error(err)
					return
				}
			}
		})
		wg.Go(func() {
			for range 200 {
				if _, err := Maintain(ctx, reclaimRequest(root)); err != nil && !errors.Is(err, ErrStagingBusy) {
					t.Error(err)
					return
				}
			}
		})
		wg.Wait()
		if _, err := Maintain(ctx, reclaimRequest(root)); err != nil {
			t.Fatal(err)
		}
		assertAdmissionNames(t, root, admitted...)
	})
}

func TestReclaimInterruptionLeavesAConsistentStore(t *testing.T) {
	ctx := context.Background()
	for _, at := range []string{"start", "renamed", "unrecorded", "removing"} {
		t.Run(at, func(t *testing.T) {
			root := admissionRoot(t)
			catalogRoot := admissionRoot(t)
			catalog, err := OpenCatalog(root, catalogRoot)
			if err != nil {
				t.Fatal(err)
			}
			defer catalog.Close()
			id := stageForReclaim(t, root)
			if err := catalog.RegisterReceived(ctx, id, reclaimSnapshot); err != nil {
				t.Fatal(err)
			}
			m := reclaimRequest(root)
			m.Catalog = catalogRoot
			m.checkpoint = func(step string) error {
				if step == at {
					return errors.New("interrupted")
				}
				return nil
			}
			if _, err := Maintain(ctx, m); err == nil {
				t.Fatal("not interrupted")
			}
			// Either the stage is untouched or it can no longer be used at all.
			_, err = catalog.Lookup(ctx, id)
			if (at == "start") != (err == nil) {
				t.Fatalf("lookup after interruption: %v", err)
			}
			// Admission still accounts for what is left.
			fresh, err := Receive(ctx, root, reclaimSnapshot, MaximumLimits())
			if err != nil {
				t.Fatal(err)
			}
			m.checkpoint = nil
			if _, err := Maintain(ctx, m); err != nil {
				t.Fatal(err)
			}
			assertAdmissionNames(t, root, filepath.Base(fresh))
			assertAdmissionNames(t, catalogRoot)
		})
	}
}

func TestReclaimRestoresExhaustedAdmission(t *testing.T) {
	root := admissionRoot(t)
	ctx := context.Background()
	budget := admissionBudget{bytes: 1 << 20, stages: 2}
	for range 2 {
		p, err := receiveForAdmission(ctx, root, reclaimSnapshot, budget, renameNoReplace)
		if err != nil {
			t.Fatal(err)
		}
		ageTree(t, p)
	}
	if _, err := receiveForAdmission(ctx, root, reclaimSnapshot, budget, renameNoReplace); !errors.Is(err, ErrStagingCapacity) {
		t.Fatal(err)
	}
	if _, err := Maintain(ctx, reclaimRequest(root)); err != nil {
		t.Fatal(err)
	}
	if _, err := receiveForAdmission(ctx, root, reclaimSnapshot, budget, renameNoReplace); err != nil {
		t.Fatal(err)
	}
}
