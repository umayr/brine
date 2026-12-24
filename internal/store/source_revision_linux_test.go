//go:build linux

package store_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/store"
)

const (
	sourceTestName     = "workspace"
	sourceTestOriginal = "value = 1\n"
	sourceTestEdited   = "value = 2\n"
)

func sourceTestOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func sourceTestWorkspace(t *testing.T) (*store.FSStore, string, string) {
	t.Helper()
	dataDir := t.TempDir()
	s, err := store.NewFSStore(dataDir)
	sourceTestOK(t, err)
	_, err = s.Create(sourceTestName, sourceTestOriginal)
	sourceTestOK(t, err)
	stacks := filepath.Join(dataDir, "stacks")
	return s, filepath.Join(stacks, sourceTestName), filepath.Join(stacks, ".source-restore-"+sourceTestName)
}

func sourceTestReview(t *testing.T, s *store.FSStore) store.SourceView {
	t.Helper()
	v, err := s.ReviewSource(context.Background(), sourceTestName)
	sourceTestOK(t, err)
	if v.Baseline == "" {
		t.Fatal("review returned an empty baseline")
	}
	return v
}

func sourceTestRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	sourceTestOK(t, err)
	return b
}

func sourceTestAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Lstat(%s) = %v, want not exist", path, err)
	}
}

func sourceTestWrite(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	sourceTestOK(t, os.MkdirAll(filepath.Dir(p), 0700))
	sourceTestOK(t, os.WriteFile(p, []byte(content), 0600))
}

func TestFSStoreSourceLineageBeyondOldLimit(t *testing.T) {
	ctx := context.Background()
	s, _, _ := sourceTestWorkspace(t)
	for i := 1; i <= 101; i++ {
		v := sourceTestReview(t, s)
		id := fmt.Sprintf("%064x", i)
		sourceTestOK(t, s.CommitSource(ctx, sourceTestName, v.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
			return store.SourceUpdate{NewRevisions: []string{id}}, nil
		}))
	}
	if got := sourceTestReview(t, s); len(got.Revisions) != 101 || string(got.Files["compose.pkl"]) != sourceTestOriginal {
		t.Fatal("the 101st checkpoint did not persist without changing source")
	}
}

func TestFSStoreSourceCaptureBinding(t *testing.T) {
	ctx := context.Background()
	s, dir, stage := sourceTestWorkspace(t)
	captureID := strings.Repeat("a", 64)
	initial := sourceTestReview(t, s)
	if initial.Scope != "" || len(initial.Revisions) != 0 || initial.Entrypoint != "compose.pkl" ||
		!maps.EqualFunc(initial.Files, map[string][]byte{"compose.pkl": []byte(sourceTestOriginal)}, bytes.Equal) {
		t.Fatalf("initial review = %+v", initial)
	}
	if again := sourceTestReview(t, s); again.Baseline != initial.Baseline {
		t.Fatal("baseline changed without a workspace change")
	}
	initialDir, err := os.Stat(dir)
	sourceTestOK(t, err)
	var scope string
	sourceTestOK(t, s.CommitSource(ctx, sourceTestName, initial.Baseline, func(v store.SourceView) (store.SourceUpdate, error) {
		if v.Baseline != initial.Baseline || v.Scope == "" || len(v.Revisions) != 0 ||
			v.Entrypoint != initial.Entrypoint || !maps.EqualFunc(v.Files, initial.Files, bytes.Equal) {
			t.Fatalf("capture callback view = %+v, initial review = %+v", v, initial)
		}
		scope = v.Scope
		return store.SourceUpdate{NewRevisions: []string{captureID}}, nil
	}))
	captured := sourceTestReview(t, s)
	if captured.Scope != scope || !slices.Equal(captured.Revisions, []string{captureID}) || captured.Baseline == initial.Baseline ||
		captured.Entrypoint != initial.Entrypoint || !maps.EqualFunc(captured.Files, initial.Files, bytes.Equal) {
		t.Fatalf("review after capture = %+v", captured)
	}
	capturedDir, err := os.Stat(dir)
	sourceTestOK(t, err)
	if !os.SameFile(initialDir, capturedDir) {
		t.Fatal("retain-only capture replaced the workspace directory")
	}
	sourceTestAbsent(t, stage)

	// Edit only the bytes (same length, with no metadata update through the store).
	sourceTestWrite(t, dir, "compose.pkl", sourceTestEdited)
	err = s.CommitSource(ctx, sourceTestName, captured.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
		t.Fatal("stale commit invoked the callback")
		return store.SourceUpdate{}, nil
	})
	if !errors.Is(err, store.ErrSourceStale) {
		t.Fatalf("CommitSource after edit = %v, want ErrSourceStale", err)
	}
	edited := sourceTestReview(t, s)
	if edited.Baseline == captured.Baseline || edited.Scope != scope || !slices.Equal(edited.Revisions, []string{captureID}) ||
		string(edited.Files["compose.pkl"]) != sourceTestEdited {
		t.Fatalf("review after rejected commit = %+v", edited)
	}
	sourceTestAbsent(t, stage)

	// A new registration of the same name does not inherit the previous lineage.
	sourceTestOK(t, s.Delete(sourceTestName))
	_, err = s.Create(sourceTestName, sourceTestOriginal)
	sourceTestOK(t, err)
	recreated := sourceTestReview(t, s)
	if recreated.Scope != "" || len(recreated.Revisions) != 0 {
		t.Fatalf("recreated workspace inherited history: %+v", recreated)
	}
	sourceTestOK(t, s.CommitSource(ctx, sourceTestName, recreated.Baseline, func(v store.SourceView) (store.SourceUpdate, error) {
		return store.SourceUpdate{NewRevisions: []string{strings.Repeat("b", 64)}}, nil
	}))
	if got := sourceTestReview(t, s).Scope; got == "" || got == scope {
		t.Fatalf("recreated workspace scope = %q, previous scope = %q", got, scope)
	}
}

func TestFSStoreSourceAutoCheckpointPreferenceDoesNotRewriteSource(t *testing.T) {
	ctx := context.Background()
	s, dir, stage := sourceTestWorkspace(t)
	initial := sourceTestReview(t, s)
	enabled := true
	if err := s.CommitSource(ctx, sourceTestName, initial.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
		return store.SourceUpdate{SetAutoCheckpoint: true, AutoCheckpoint: &enabled}, nil
	}); !errors.Is(err, store.ErrSourceUnavailable) {
		t.Fatalf("enabled with no retained baseline: %v", err)
	}
	id := strings.Repeat("a", 64)
	sourceTestOK(t, s.CommitSource(ctx, sourceTestName, initial.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
		return store.SourceUpdate{SetAutoCheckpoint: true, AutoCheckpoint: &enabled, NewRevisions: []string{id}}, nil
	}))
	stack, err := s.Get(sourceTestName)
	sourceTestOK(t, err)
	if stack.AutoCheckpoint == nil || !*stack.AutoCheckpoint || len(stack.SourceHistory.Revisions) != 1 {
		t.Fatal("missing preference or baseline")
	}
	latest := sourceTestReview(t, s)
	enabled = false
	sourceTestOK(t, s.CommitSource(ctx, sourceTestName, latest.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
		return store.SourceUpdate{SetAutoCheckpoint: true, AutoCheckpoint: &enabled}, nil
	}))
	stack, err = s.Get(sourceTestName)
	sourceTestOK(t, err)
	if stack.AutoCheckpoint == nil || *stack.AutoCheckpoint || !slices.Equal(stack.SourceHistory.Revisions, []string{id}) || string(sourceTestRead(t, filepath.Join(dir, "compose.pkl"))) != sourceTestOriginal {
		t.Fatal("disabling modified lineage or source")
	}
	sourceTestAbsent(t, stage)
}

func TestFSStoreSourceRestoreReplacesTreeAndAppendsHistory(t *testing.T) {
	ctx := context.Background()
	s, dir, stage := sourceTestWorkspace(t)
	const nested = "modules/shared/values.pkl"
	sourceTestWrite(t, dir, "release.pkl", "release = true\n")
	sourceTestWrite(t, dir, nested, sourceTestOriginal)
	sourceTestOK(t, s.SetEntrypoint(sourceTestName, "release.pkl"))
	captureID, rescueID, restoreID := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	snapshot := sourceTestReview(t, s)
	if snapshot.Entrypoint != "release.pkl" || string(snapshot.Files[nested]) != sourceTestOriginal {
		t.Fatalf("snapshot omitted entrypoint or nested source: %+v", snapshot)
	}
	sourceTestOK(t, s.CommitSource(ctx, sourceTestName, snapshot.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
		return store.SourceUpdate{NewRevisions: []string{captureID}}, nil
	}))
	sourceTestWrite(t, dir, nested, sourceTestEdited)
	sourceTestWrite(t, dir, "draft.pkl", "draft = true\n")
	sourceTestWrite(t, dir, "draft/only.pkl", "draftOnly = true\n")
	sourceTestOK(t, s.SetEntrypoint(sourceTestName, "draft.pkl"))
	live := sourceTestReview(t, s)
	metaPath := filepath.Join(dir, "meta.json")
	liveMeta := sourceTestRead(t, metaPath)

	// Pin the old directory inode so identity cannot be confused by inode reuse.
	oldDir, err := os.Open(dir)
	sourceTestOK(t, err)
	defer oldDir.Close()
	oldInfo, err := oldDir.Stat()
	sourceTestOK(t, err)
	sourceTestOK(t, s.CommitSource(ctx, sourceTestName, live.Baseline, func(v store.SourceView) (store.SourceUpdate, error) {
		if v.Scope != live.Scope || v.Entrypoint != "draft.pkl" || !slices.Equal(v.Revisions, []string{captureID}) ||
			!maps.EqualFunc(v.Files, live.Files, bytes.Equal) {
			t.Fatalf("restore callback view = %+v, live review = %+v", v, live)
		}
		if !bytes.Equal(sourceTestRead(t, metaPath), liveMeta) || string(sourceTestRead(t, filepath.Join(dir, nested))) != sourceTestEdited {
			t.Fatal("restore modified the workspace before the callback returned")
		}
		sourceTestAbsent(t, stage)
		return store.SourceUpdate{
			NewRevisions: []string{rescueID, restoreID},
			Entrypoint:   snapshot.Entrypoint,
			Files:        snapshot.Files,
			By:           "sso:bob",
		}, nil
	}))
	newInfo, err := os.Stat(dir)
	sourceTestOK(t, err)
	if os.SameFile(oldInfo, newInfo) {
		t.Fatal("restore edited the workspace in place instead of replacing the directory")
	}
	restored := sourceTestReview(t, s)
	if restored.Baseline == live.Baseline || restored.Scope != live.Scope || restored.Scope == "" ||
		!slices.Equal(restored.Revisions, []string{captureID, rescueID, restoreID}) ||
		!maps.EqualFunc(restored.Files, snapshot.Files, bytes.Equal) {
		t.Fatalf("restored view = %+v, source snapshot = %+v", restored, snapshot)
	}
	stack, err := s.Get(sourceTestName)
	sourceTestOK(t, err)
	if want := filepath.Join(dir, snapshot.Entrypoint); stack.PklPath != want {
		t.Fatalf("restored entrypoint path = %q, want %q", stack.PklPath, want)
	}
	if _, ok := stack.ChangedBy["sso:bob"]; !ok {
		t.Fatalf("restored by %v", stack.ChangedBy)
	}
	sourceTestAbsent(t, filepath.Join(dir, "draft.pkl"))
	sourceTestAbsent(t, filepath.Join(dir, "draft"))
	sourceTestAbsent(t, stage)
}

func TestFSStoreSourcePrePublicationFailure(t *testing.T) {
	ctx := context.Background()
	s, dir, stage := sourceTestWorkspace(t)
	before := sourceTestReview(t, s)
	metaPath := filepath.Join(dir, "meta.json")
	meta := sourceTestRead(t, metaPath)
	archiveErr := errors.New("synthetic archive write failure")
	for _, tc := range []struct {
		name     string
		entry    string
		buildErr error
		wantErr  error
	}{
		{"callback error", "release.pkl", archiveErr, archiveErr},
		{"missing entrypoint", "missing.pkl", nil, store.ErrSourceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := s.CommitSource(ctx, sourceTestName, before.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
				return store.SourceUpdate{
					NewRevisions: []string{strings.Repeat("a", 64)},
					Entrypoint:   tc.entry,
					Files:        map[string][]byte{"release.pkl": []byte(sourceTestEdited)},
				}, tc.buildErr
			})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("CommitSource = %v, want %v", err, tc.wantErr)
			}
			after := sourceTestReview(t, s)
			if after.Baseline != before.Baseline || after.Scope != "" || len(after.Revisions) != 0 ||
				!bytes.Equal(sourceTestRead(t, metaPath), meta) {
				t.Fatalf("failed commit changed workspace: before = %+v, after = %+v", before, after)
			}
			sourceTestAbsent(t, filepath.Join(dir, "release.pkl"))
			sourceTestAbsent(t, stage)
		})
	}
}

func TestFSStoreSourceRejectsExtraFilesAndUnsafeLinks(t *testing.T) {
	for _, kind := range []string{"extra file", "file symlink", "directory symlink", "hard link"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			s, dir, stage := sourceTestWorkspace(t)
			before := sourceTestReview(t, s)
			external := t.TempDir()
			sourceTestWrite(t, external, "target.pkl", sourceTestOriginal)
			target := filepath.Join(external, "target.pkl")
			var unexpected string
			switch kind {
			case "extra file":
				unexpected = filepath.Join(dir, ".notes")
				sourceTestWrite(t, dir, ".notes", "keep me\n")
			case "file symlink":
				unexpected = filepath.Join(dir, "linked.pkl")
				sourceTestOK(t, os.Symlink(target, unexpected))
			case "directory symlink":
				unexpected = filepath.Join(dir, "linked")
				sourceTestOK(t, os.Symlink(external, unexpected))
			case "hard link":
				unexpected = filepath.Join(dir, "linked.pkl")
				sourceTestOK(t, os.Link(target, unexpected))
			}
			if _, err := s.ReviewSource(ctx, sourceTestName); !errors.Is(err, store.ErrSourceUnavailable) {
				t.Fatalf("ReviewSource = %v, want ErrSourceUnavailable", err)
			}
			err := s.CommitSource(ctx, sourceTestName, before.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
				t.Fatal("commit invoked the callback with an unsafe workspace")
				return store.SourceUpdate{}, nil
			})
			if !errors.Is(err, store.ErrSourceUnavailable) {
				t.Fatalf("CommitSource = %v, want ErrSourceUnavailable", err)
			}
			_, err = os.Lstat(unexpected)
			sourceTestOK(t, err)
			if got := string(sourceTestRead(t, target)); got != sourceTestOriginal {
				t.Fatalf("external target changed: %q", got)
			}
			sourceTestAbsent(t, stage)
		})
	}
}

func TestFSStoreSourceInterruptedFenceBlocksAccess(t *testing.T) {
	ctx := context.Background()
	s, dir, stage := sourceTestWorkspace(t)
	before := sourceTestReview(t, s)
	metaPath := filepath.Join(dir, "meta.json")
	meta := sourceTestRead(t, metaPath)
	// Simulate a surviving staging directory, then reopen the store.
	sourceTestWrite(t, stage, "compose.pkl", sourceTestEdited)
	s, err := store.NewFSStore(filepath.Dir(filepath.Dir(dir)))
	sourceTestOK(t, err)
	if _, err := s.ReviewSource(ctx, sourceTestName); !errors.Is(err, store.ErrSourceInterrupted) {
		t.Fatalf("ReviewSource = %v, want ErrSourceInterrupted", err)
	}
	err = s.CommitSource(ctx, sourceTestName, before.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
		t.Fatal("fenced commit invoked the callback")
		return store.SourceUpdate{}, nil
	})
	if !errors.Is(err, store.ErrSourceInterrupted) {
		t.Fatalf("CommitSource = %v, want ErrSourceInterrupted", err)
	}
	if _, err := s.Get(sourceTestName); !errors.Is(err, store.ErrSourceInterrupted) {
		t.Fatalf("Get = %v, want ErrSourceInterrupted", err)
	}
	if _, err := s.Update(sourceTestName, "value = 3\n"); !errors.Is(err, store.ErrSourceInterrupted) {
		t.Fatalf("Update = %v, want ErrSourceInterrupted", err)
	}
	// Delete reports a refused registration lookup without exposing its cause.
	if err := s.Delete(sourceTestName); err == nil {
		t.Fatal("Delete succeeded despite the interrupted publication fence")
	}
	if !bytes.Equal(sourceTestRead(t, metaPath), meta) ||
		string(sourceTestRead(t, filepath.Join(dir, "compose.pkl"))) != sourceTestOriginal ||
		string(sourceTestRead(t, filepath.Join(stage, "compose.pkl"))) != sourceTestEdited {
		t.Fatal("fenced operations changed the live or staged tree")
	}
}

// A second manager over the same data directory cannot publish source while the
// first one is publishing: they contend on the root inode, not on a mutex.
func TestFSStoreSourceCommitExcludesAnotherWriter(t *testing.T) {
	s, dir, _ := sourceTestWorkspace(t)
	other, err := store.NewFSStore(filepath.Dir(filepath.Dir(dir)))
	sourceTestOK(t, err)
	before := sourceTestReview(t, s)
	sourceTestOK(t, s.CommitSource(context.Background(), sourceTestName, before.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
		err := other.CommitSource(context.Background(), sourceTestName, before.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
			t.Error("a second writer's callback ran")
			return store.SourceUpdate{}, nil
		})
		if !errors.Is(err, store.ErrSourceUnavailable) {
			t.Errorf("concurrent CommitSource = %v, want ErrSourceUnavailable", err)
		}
		return store.SourceUpdate{NewRevisions: []string{strings.Repeat("a", 64)}}, nil
	}))
}

// A bound config kept beside the Pkl files is part of the retained source: a
// restore brings back its content, and a file added later is removed.
func TestFSStoreSourceCarriesABoundConfig(t *testing.T) {
	ctx := context.Background()
	s, dir, _ := sourceTestWorkspace(t)
	sourceTestOK(t, s.WriteFile(sourceTestName, "nginx.conf", "server {}\n"))
	snapshot := sourceTestReview(t, s)
	if string(snapshot.Files["nginx.conf"]) != "server {}\n" {
		t.Fatalf("snapshot omitted the config: %+v", snapshot.Files)
	}
	if _, ok := snapshot.Files["meta.json"]; ok {
		t.Fatal("the stack's metadata is part of the source")
	}
	id := strings.Repeat("a", 64)
	sourceTestOK(t, s.CommitSource(ctx, sourceTestName, snapshot.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
		return store.SourceUpdate{NewRevisions: []string{id}}, nil
	}))
	sourceTestOK(t, s.WriteFile(sourceTestName, "nginx.conf", "server { listen 81; }\n"))
	sourceTestOK(t, s.WriteFile(sourceTestName, "extra.conf", "x\n"))
	live := sourceTestReview(t, s)
	sourceTestOK(t, s.CommitSource(ctx, sourceTestName, live.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
		return store.SourceUpdate{NewRevisions: []string{strings.Repeat("b", 64), strings.Repeat("c", 64)}, Entrypoint: snapshot.Entrypoint, Files: snapshot.Files}, nil
	}))
	if got := string(sourceTestRead(t, filepath.Join(dir, "nginx.conf"))); got != "server {}\n" {
		t.Fatalf("restored config = %q", got)
	}
	if st, err := s.Get(sourceTestName); err != nil || !slices.Equal(st.SourceFiles, []string{"nginx.conf"}) {
		t.Fatalf("restored record = %v, %v", st, err)
	}
	sourceTestAbsent(t, filepath.Join(dir, "extra.conf"))
}

// A file a container wrote into the folder is not source: capture leaves it out
// instead of failing, and a restore, which replaces the folder, refuses while it
// is there rather than leave it behind.
func TestFSStoreSourceIgnoresFilesBrineDidNotMake(t *testing.T) {
	ctx := context.Background()
	s, dir, stage := sourceTestWorkspace(t)
	sourceTestOK(t, s.WriteFile(sourceTestName, "nginx.conf", "server {}\n"))
	before := sourceTestReview(t, s)
	sourceTestWrite(t, dir, "acme.json", "secret")
	view := sourceTestReview(t, s)
	if _, ok := view.Files["acme.json"]; ok || !slices.Equal(view.Ignored, []string{"acme.json"}) || string(view.Files["nginx.conf"]) != "server {}\n" {
		t.Fatalf("view = %+v", view)
	}
	if view.Baseline != before.Baseline {
		t.Fatal("a file that is not source changed the baseline")
	}
	id := strings.Repeat("a", 64)
	sourceTestOK(t, s.CommitSource(ctx, sourceTestName, view.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
		return store.SourceUpdate{NewRevisions: []string{id}}, nil
	}))
	view = sourceTestReview(t, s)
	err := s.CommitSource(ctx, sourceTestName, view.Baseline, func(v store.SourceView) (store.SourceUpdate, error) {
		return store.SourceUpdate{NewRevisions: []string{strings.Repeat("b", 64), strings.Repeat("c", 64)}, Entrypoint: v.Entrypoint, Files: v.Files}, nil
	})
	if !errors.Is(err, store.ErrSourceUnavailable) || !strings.Contains(err.Error(), "acme.json") || !strings.Contains(err.Error(), "move them out") {
		t.Fatalf("restore beside a file that would be lost = %v", err)
	}
	if got := string(sourceTestRead(t, filepath.Join(dir, "acme.json"))); got != "secret" {
		t.Fatalf("the file changed: %q", got)
	}
	sourceTestAbsent(t, stage)
}

// A plain file name in any other case of the stack's metadata is not source.
func TestFSStoreSourceRefusesMetadataLookalike(t *testing.T) {
	s, dir, _ := sourceTestWorkspace(t)
	sourceTestWrite(t, dir, "META.JSON", "{}")
	if _, err := s.ReviewSource(context.Background(), sourceTestName); !errors.Is(err, store.ErrSourceUnavailable) {
		t.Fatalf("ReviewSource = %v", err)
	}
}

// A file the stack keeps that is gone, or is a folder now, is a source that
// cannot be read, as a deploy finds it.
func TestFSStoreSourceNeedsEveryKeptFile(t *testing.T) {
	s, dir, _ := sourceTestWorkspace(t)
	sourceTestOK(t, s.WriteFile(sourceTestName, "nginx.conf", "server {}\n"))
	sourceTestReview(t, s)
	sourceTestOK(t, os.Remove(filepath.Join(dir, "nginx.conf")))
	if _, err := s.ReviewSource(context.Background(), sourceTestName); !errors.Is(err, store.ErrSourceUnavailable) {
		t.Fatalf("missing: %v", err)
	}
	sourceTestOK(t, os.MkdirAll(filepath.Join(dir, "nginx.conf", "sub"), 0o700))
	sourceTestWrite(t, filepath.Join(dir, "nginx.conf"), "sub/x.pkl", "x = 1\n")
	if _, err := s.ReviewSource(context.Background(), sourceTestName); !errors.Is(err, store.ErrSourceUnavailable) {
		t.Fatalf("folder: %v", err)
	}
}

// Capture and a deploy name the same files.
func TestFSStoreSourceAndDeployListTheSameFiles(t *testing.T) {
	s, dir, _ := sourceTestWorkspace(t)
	sourceTestWrite(t, dir, "lib/x.pkl", "x = 1\n")
	sourceTestWrite(t, dir, "lib/sub/PklProject", "p\n")
	sourceTestOK(t, s.WriteFile(sourceTestName, "nginx.conf", "server {}\n"))
	view := sourceTestReview(t, s)
	files, err := s.SourceFiles(sourceTestName)
	sourceTestOK(t, err)
	names := slices.Sorted(maps.Keys(view.Files))
	slices.Sort(files)
	if !slices.Equal(names, files) {
		t.Fatalf("capture = %v, deploy = %v", names, files)
	}
}

// A config kept below the top level is part of the retained source: a restore
// brings back its content and its folders, and a file added later is removed.
func TestFSStoreSourceCarriesANestedConfig(t *testing.T) {
	ctx := context.Background()
	s, dir, _ := sourceTestWorkspace(t)
	sourceTestOK(t, s.WriteFile(sourceTestName, "conf/nginx.conf", "server {}\n"))
	sourceTestOK(t, s.WriteFile(sourceTestName, "conf/sites/default.conf", "listen 80;\n"))
	snapshot := sourceTestReview(t, s)
	if string(snapshot.Files["conf/nginx.conf"]) != "server {}\n" || string(snapshot.Files["conf/sites/default.conf"]) != "listen 80;\n" {
		t.Fatalf("snapshot omitted the configs: %+v", snapshot.Files)
	}
	sourceTestOK(t, s.CommitSource(ctx, sourceTestName, snapshot.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
		return store.SourceUpdate{NewRevisions: []string{strings.Repeat("a", 64)}}, nil
	}))
	sourceTestOK(t, s.WriteFile(sourceTestName, "conf/nginx.conf", "server { listen 81; }\n"))
	sourceTestOK(t, s.WriteFile(sourceTestName, "conf/extra.conf", "x\n"))
	sourceTestOK(t, s.WriteFile(sourceTestName, "other/more.conf", "y\n"))
	live := sourceTestReview(t, s)
	sourceTestOK(t, s.CommitSource(ctx, sourceTestName, live.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
		return store.SourceUpdate{NewRevisions: []string{strings.Repeat("b", 64), strings.Repeat("c", 64)}, Entrypoint: snapshot.Entrypoint, Files: snapshot.Files}, nil
	}))
	if got := string(sourceTestRead(t, filepath.Join(dir, "conf", "nginx.conf"))); got != "server {}\n" {
		t.Fatalf("restored config = %q", got)
	}
	if got := string(sourceTestRead(t, filepath.Join(dir, "conf", "sites", "default.conf"))); got != "listen 80;\n" {
		t.Fatalf("restored nested config = %q", got)
	}
	if info, err := os.Stat(filepath.Join(dir, "conf", "sites")); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("restored folder: %v %v", info, err)
	}
	if st, err := s.Get(sourceTestName); err != nil || !slices.Equal(st.SourceFiles, []string{"conf/nginx.conf", "conf/sites/default.conf"}) {
		t.Fatalf("restored record = %v, %v", st, err)
	}
	sourceTestAbsent(t, filepath.Join(dir, "conf", "extra.conf"))
	sourceTestAbsent(t, filepath.Join(dir, "other"))
}

// A file a container wrote below the top level is not source either: capture
// leaves it out, a folder holding only such files is not an error, and a
// restore refuses while it is there.
func TestFSStoreSourceIgnoresNestedFilesBrineDidNotMake(t *testing.T) {
	ctx := context.Background()
	s, dir, stage := sourceTestWorkspace(t)
	sourceTestOK(t, s.WriteFile(sourceTestName, "conf/nginx.conf", "server {}\n"))
	before := sourceTestReview(t, s)
	sourceTestWrite(t, dir, "conf/cache.db", "data")
	sourceTestWrite(t, dir, "data/acme.json", "secret")
	view := sourceTestReview(t, s)
	if !slices.Equal(slices.Sorted(slices.Values(view.Ignored)), []string{"conf/cache.db", "data/acme.json"}) || string(view.Files["conf/nginx.conf"]) != "server {}\n" {
		t.Fatalf("view = %+v", view)
	}
	for p := range view.Files {
		if strings.HasSuffix(p, "cache.db") || strings.HasSuffix(p, "acme.json") {
			t.Fatalf("captured %s", p)
		}
	}
	if view.Baseline != before.Baseline {
		t.Fatal("files that are not source changed the baseline")
	}
	sourceTestOK(t, s.CommitSource(ctx, sourceTestName, view.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
		return store.SourceUpdate{NewRevisions: []string{strings.Repeat("a", 64)}}, nil
	}))
	view = sourceTestReview(t, s)
	err := s.CommitSource(ctx, sourceTestName, view.Baseline, func(v store.SourceView) (store.SourceUpdate, error) {
		return store.SourceUpdate{NewRevisions: []string{strings.Repeat("b", 64), strings.Repeat("c", 64)}, Entrypoint: v.Entrypoint, Files: v.Files}, nil
	})
	if !errors.Is(err, store.ErrSourceUnavailable) || !strings.Contains(err.Error(), "conf/cache.db") {
		t.Fatalf("restore beside files that would be lost = %v", err)
	}
	for rel, want := range map[string]string{"conf/cache.db": "data", "data/acme.json": "secret"} {
		if got := string(sourceTestRead(t, filepath.Join(dir, rel))); got != want {
			t.Fatalf("%s changed: %q", rel, got)
		}
	}
	sourceTestAbsent(t, stage)
}

// A kept nested file that is a link, or has gone, is a source that cannot be
// read.
func TestFSStoreSourceNeedsEveryKeptNestedFile(t *testing.T) {
	s, dir, _ := sourceTestWorkspace(t)
	sourceTestOK(t, s.WriteFile(sourceTestName, "conf/nginx.conf", "server {}\n"))
	sourceTestReview(t, s)
	file := filepath.Join(dir, "conf", "nginx.conf")
	outside := filepath.Join(t.TempDir(), "outside-synthetic")
	sourceTestOK(t, os.WriteFile(outside, []byte("x"), 0o600))
	sourceTestOK(t, os.Remove(file))
	sourceTestOK(t, os.Symlink(outside, file))
	if _, err := s.ReviewSource(context.Background(), sourceTestName); !errors.Is(err, store.ErrSourceUnavailable) {
		t.Fatalf("link: %v", err)
	}
	if _, err := s.SourceFiles(sourceTestName); err == nil {
		t.Fatal("a deploy accepted a link")
	}
	sourceTestOK(t, os.Remove(file))
	if _, err := s.ReviewSource(context.Background(), sourceTestName); !errors.Is(err, store.ErrSourceUnavailable) {
		t.Fatalf("missing: %v", err)
	}
}

// Capture and a deploy name the same nested files.
func TestFSStoreSourceAndDeployListTheSameNestedFiles(t *testing.T) {
	s, dir, _ := sourceTestWorkspace(t)
	sourceTestWrite(t, dir, "lib/x.pkl", "x = 1\n")
	sourceTestOK(t, s.WriteFile(sourceTestName, "conf/nginx.conf", "server {}\n"))
	sourceTestOK(t, s.WriteFile(sourceTestName, "conf/sites/default.conf", "listen 80;\n"))
	sourceTestWrite(t, dir, "conf/cache.db", "data")
	view := sourceTestReview(t, s)
	files, err := s.SourceFiles(sourceTestName)
	sourceTestOK(t, err)
	names := slices.Sorted(maps.Keys(view.Files))
	slices.Sort(files)
	if !slices.Equal(names, files) {
		t.Fatalf("capture = %v, deploy = %v", names, files)
	}
}

// Deleting a kept file leaves its folders, and an empty folder is not an error
// for capture: it is not source and is not captured.
func TestFSStoreSourceIgnoresAnEmptiedFolder(t *testing.T) {
	s, dir, _ := sourceTestWorkspace(t)
	sourceTestOK(t, s.WriteFile(sourceTestName, "conf/sub/a.conf", "x\n"))
	sourceTestOK(t, s.DeleteFile(sourceTestName, "conf/sub/a.conf"))
	if info, err := os.Stat(filepath.Join(dir, "conf", "sub")); err != nil || !info.IsDir() {
		t.Fatalf("the folder was removed: %v", err)
	}
	view := sourceTestReview(t, s)
	for p := range view.Files {
		if strings.HasPrefix(p, "conf") {
			t.Fatalf("captured %s", p)
		}
	}
}

// A binary file is part of the source: captured with its exact bytes, put back
// by a restore, and a restore never reads it as text.
func TestFSStoreSourceCapturesAndRestoresBinaryFiles(t *testing.T) {
	ctx := context.Background()
	s, dir, _ := sourceTestWorkspace(t)
	data := make([]byte, 256)
	for i := range data {
		data[i] = byte(i)
	}
	sourceTestOK(t, s.WriteFileBytes(sourceTestName, "certs/server.p12", data))
	snapshot := sourceTestReview(t, s)
	if !bytes.Equal(snapshot.Files["certs/server.p12"], data) {
		t.Fatalf("captured %d bytes", len(snapshot.Files["certs/server.p12"]))
	}
	captureID, restoreID, rescueID := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	sourceTestOK(t, s.CommitSource(ctx, sourceTestName, snapshot.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
		return store.SourceUpdate{NewRevisions: []string{captureID}}, nil
	}))
	sourceTestOK(t, s.WriteFileBytes(sourceTestName, "certs/server.p12", []byte{0, 0, 0}))
	live := sourceTestReview(t, s)
	sourceTestOK(t, s.CommitSource(ctx, sourceTestName, live.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
		return store.SourceUpdate{NewRevisions: []string{rescueID, restoreID}, Entrypoint: snapshot.Entrypoint, Files: snapshot.Files}, nil
	}))
	if got := sourceTestRead(t, filepath.Join(dir, "certs", "server.p12")); !bytes.Equal(got, data) {
		t.Fatalf("restored %d bytes", len(got))
	}
}

// A folder below the stack's own is made 0700 by a save and by a restore; an
// older 0755 one is still source; one others can write to is not, and the
// message names it and the fix.
func TestFSStoreSourceFolderModes(t *testing.T) {
	ctx := context.Background()
	s, dir, _ := sourceTestWorkspace(t)
	sourceTestOK(t, s.WriteFile(sourceTestName, "conf/sub/a.conf", "x\n"))
	for _, d := range []string{"conf", "conf/sub"} {
		if info, err := os.Stat(filepath.Join(dir, d)); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v %v", d, info, err)
		}
	}
	snap := sourceTestReview(t, s)
	captureID, rescueID, restoreID := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	sourceTestOK(t, s.CommitSource(ctx, sourceTestName, snap.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
		return store.SourceUpdate{NewRevisions: []string{captureID}}, nil
	}))
	// An older folder, 0755, is accepted.
	sourceTestOK(t, os.Chmod(filepath.Join(dir, "conf"), 0o755))
	if v := sourceTestReview(t, s); string(v.Files["conf/sub/a.conf"]) != "x\n" {
		t.Fatalf("an old 0755 folder: %v", v.Files)
	}
	// One others can write to is refused, naming it and what to do.
	sourceTestOK(t, os.Chmod(filepath.Join(dir, "conf", "sub"), 0o777))
	_, err := s.ReviewSource(ctx, sourceTestName)
	if err == nil || !strings.Contains(err.Error(), "conf/sub") || !strings.Contains(err.Error(), "chmod 700") || !errors.Is(err, store.ErrSourceUnavailable) {
		t.Fatalf("a writable folder: %v", err)
	}
	sourceTestOK(t, os.Chmod(filepath.Join(dir, "conf", "sub"), 0o700))
	// Restore puts nested folders back 0700 and the file back.
	live := sourceTestReview(t, s)
	sourceTestOK(t, s.WriteFile(sourceTestName, "conf/sub/a.conf", "changed\n"))
	live = sourceTestReview(t, s)
	sourceTestOK(t, s.CommitSource(ctx, sourceTestName, live.Baseline, func(store.SourceView) (store.SourceUpdate, error) {
		return store.SourceUpdate{NewRevisions: []string{rescueID, restoreID}, Entrypoint: snap.Entrypoint, Files: snap.Files}, nil
	}))
	if got := sourceTestRead(t, filepath.Join(dir, "conf", "sub", "a.conf")); string(got) != "x\n" {
		t.Fatalf("restored %q", got)
	}
	for _, d := range []string{"conf", "conf/sub"} {
		if info, err := os.Stat(filepath.Join(dir, d)); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("after restore %s: %v %v", d, info, err)
		}
	}
	if v := sourceTestReview(t, s); string(v.Files["conf/sub/a.conf"]) != "x\n" {
		t.Fatalf("history after restore: %v", v.Files)
	}
}

// Pkl is source only from 0700 folders: a folder that is not, which a container
// of the same user could have made, makes history unavailable when it holds
// Pkl, and a plain unrecorded file there is only ignored. A folder of ignored
// data does not count against the entries a walk allows.
func TestFSStoreSourceTakesPklOnlyFromPrivateFolders(t *testing.T) {
	ctx := context.Background()
	s, dir, _ := sourceTestWorkspace(t)
	sourceTestOK(t, s.WriteFile(sourceTestName, "conf/a.conf", "x\n"))
	data := filepath.Join(dir, "data")
	sourceTestOK(t, os.Mkdir(data, 0o755))
	sourceTestOK(t, os.Chmod(data, 0o755))
	sourceTestWrite(t, dir, "data/x.txt", "ignored\n")
	if v := sourceTestReview(t, s); string(v.Files["conf/a.conf"]) != "x\n" || v.Files["data/x.txt"] != nil {
		t.Fatalf("plain file in a 0755 folder: %v", v.Files)
	}
	sourceTestOK(t, os.WriteFile(filepath.Join(data, "x.pkl"), []byte("x = 1\n"), 0o600))
	_, err := s.ReviewSource(ctx, sourceTestName)
	if err == nil || !errors.Is(err, store.ErrSourceUnavailable) || !strings.Contains(err.Error(), "the folder data holds Pkl files; run chmod 700 on it") {
		t.Fatalf("Pkl in a 0755 folder: %v", err)
	}
	sourceTestOK(t, os.Chmod(data, 0o700))
	if v := sourceTestReview(t, s); string(v.Files["data/x.pkl"]) != "x = 1\n" {
		t.Fatalf("Pkl in a 0700 folder: %v", v.Files)
	}
	// Much data a container keeps does not make history unavailable.
	sourceTestOK(t, os.Remove(filepath.Join(data, "x.pkl")))
	for i := range 400 {
		sourceTestOK(t, os.WriteFile(filepath.Join(data, "f"+strconv.Itoa(i)), []byte("d"), 0o600))
	}
	if v := sourceTestReview(t, s); string(v.Files["conf/a.conf"]) != "x\n" || len(v.Ignored) < 400 {
		t.Fatalf("a data folder: %d ignored", len(v.Ignored))
	}
}

// A save cut off by a crash leaves its temporary file, which must not make the
// stack's source unreadable.
func TestSourceReviewPastAnUnfinishedSave(t *testing.T) {
	s, dir, _ := sourceTestWorkspace(t)
	left := filepath.Join(dir, ".meta-0123456789abcdef0123456789abcdef")
	sourceTestOK(t, os.WriteFile(left, []byte("half"), 0o600))
	if v := sourceTestReview(t, s); len(v.Files) != 1 {
		t.Fatal(v.Files)
	}
	sourceTestAbsent(t, left)
}

// History does not say which revisions an agent wrote, so once one did, a restore
// is held as a draft is. Without an agent it is not.
func TestRestoreAfterAnAgentIsHeld(t *testing.T) {
	restore := func(s *store.FSStore, id int, text string) {
		t.Helper()
		v := sourceTestReview(t, s)
		sourceTestOK(t, s.CommitSource(t.Context(), sourceTestName, v.Baseline, func(v store.SourceView) (store.SourceUpdate, error) {
			return store.SourceUpdate{NewRevisions: []string{fmt.Sprintf("%064x", id)}, Entrypoint: v.Entrypoint, Files: map[string][]byte{v.Entrypoint: []byte(text)}}, nil
		}))
	}
	held := func(s *store.FSStore, want bool) {
		t.Helper()
		if got, err := s.AgentUnseen(sourceTestName); err != nil || got != want {
			t.Fatalf("held %v, %v", got, err)
		}
	}
	s, _, _ := sourceTestWorkspace(t)
	restore(s, 1, "x = 1\n")
	held(s, false)
	entry := sourceTestReview(t, s).Entrypoint
	before, err := s.SourceDigest(sourceTestName)
	sourceTestOK(t, err)
	sourceTestOK(t, s.MarkAgentSource(sourceTestName, before))
	sourceTestOK(t, s.WriteFile(sourceTestName, entry, "x = 2 // agent\n"))
	held(s, true)
	restore(s, 2, "x = 1\n")
	held(s, false)
	restore(s, 3, "x = 2 // agent\n")
	held(s, true)
	sourceTestOK(t, s.AgentSourceSeen(sourceTestName, time.Now().Add(time.Second)))
	held(s, false)
	restore(s, 4, "x = 3 // agent, never planned\n")
	held(s, true)
}
