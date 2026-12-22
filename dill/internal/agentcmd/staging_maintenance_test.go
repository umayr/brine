package agentcmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/preflight"
	"github.com/umayr/brine/dill/internal/prepared"
	"github.com/umayr/brine/dill/internal/projectsnapshot"
)

// oldStage publishes a real stage and backdates it past the default age.
func oldStage(t *testing.T, root string) string {
	t.Helper()
	body := []byte("synthetic")
	path, err := projectsnapshot.Receive(context.Background(), root, projectsnapshot.Snapshot{Entrypoint: "main.pkl",
		Files: []projectsnapshot.Entry{{Path: "main.pkl", Content: body, SHA256: sha256.Sum256(body)}}}, projectsnapshot.MaximumLimits())
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := filepath.WalkDir(path, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(p, old, old)
	}); err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(filepath.Base(path), "snapshot-")
}

func stagedRow(n int, stack, stage, state, effects string) deploymentRecord {
	r := journalStatusRow(n, stack, "create", state, effects)
	r.StageID = stage
	if state == "succeeded" {
		r.Owned = []operation.ManagedResource{{Kind: "container", Name: stack + "_web", ID: strings.Repeat("d", 64)}, {Kind: "network", Name: stack, ID: strings.Repeat("e", 64)}}
	}
	return r
}

func publishCandidate(t *testing.T, dir, stage string, issued time.Time) {
	t.Helper()
	store, err := prepared.OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	_, err = store.Publish(prepared.Record{Version: prepared.RecordVersion, JournalID: strings.Repeat("a", 32), PriorRequestID: strings.Repeat("2", 32), StageID: stage,
		ManifestDigest: operation.Digest("manifest"), ToolchainDigest: operation.Digest("toolchain"), PolicyDigest: operation.Digest("policy"),
		IssuedAt: issued, ExpiresAt: issued.Add(prepared.MaxLifetime),
		Update: prepared.BoundUpdate{Target: preflight.Target{Engine: "docker", EndpointDigest: operation.Digest("endpoint"), QualifiedIdentityDigest: operation.Digest("daemon")},
			Stack: "demo", NetworkID: strings.Repeat("d", 64), InputDigest: operation.Digest("input"), SelectionDigest: operation.Digest("selection"),
			Replacements: []prepared.Replacement{{Service: "web", ContainerName: "demo_web", OldID: strings.Repeat("c", 64), Image: "docker.io/library/alpine@sha256:" + strings.Repeat("a", 64), ImageID: "sha256:" + strings.Repeat("b", 64)}}}}, issued)
	if err != nil {
		t.Fatal(err)
	}
}

func runStagingCLI(t *testing.T, command string, args ...string) (stagingSummary, string, int) {
	t.Helper()
	var out, diagnostics bytes.Buffer
	code := Main(append([]string{command}, args...), &out, &diagnostics, false)
	var summary stagingSummary
	if out.Len() != 0 {
		if err := json.Unmarshal(out.Bytes(), &summary); err != nil {
			t.Fatal(err)
		}
	}
	return summary, diagnostics.String(), code
}

func stagedNames(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, e := range entries {
		ids = append(ids, strings.TrimPrefix(e.Name(), "snapshot-"))
	}
	return ids
}

func TestStagingReclaimKeepsEveryReferenceKind(t *testing.T) {
	root, state, store := historyDirectory(t), historyDirectory(t), historyDirectory(t)
	live, partial, candidate, expired, unused := oldStage(t, root), oldStage(t, root), oldStage(t, root), oldStage(t, root), oldStage(t, root)
	writeJournalStatusFixture(t, state, journalStatusFixture(t, 2, []deploymentRecord{
		stagedRow(1, "live", live, "succeeded", "complete"),
		stagedRow(2, "partial", partial, "failed", "partial"),
	}))
	publishCandidate(t, store, candidate, time.Now())
	publishCandidate(t, store, expired, time.Now().Add(-time.Hour))
	args := []string{"--staging-root", root, "--state-dir", state, "--prepared-store", store}

	report, diagnostics, code := runStagingCLI(t, "staging-report", args...)
	if code != 0 || report.Total.Trees != 5 || report.Referenced.Trees != 3 || report.Reclaimable.Trees != 2 || report.Reclaimed.Trees != 0 {
		t.Fatalf("report %d %s %+v", code, diagnostics, report)
	}
	kinds := map[string][]string{live: {refLive}, partial: {refRecovery}, candidate: {refCandidate}}
	for _, tree := range report.Trees {
		if !slices.Equal(tree.References, kinds[tree.ID]) {
			t.Fatalf("references of %s: %v", tree.ID, tree.References)
		}
	}
	if len(stagedNames(t, root)) != 5 {
		t.Fatal("report removed a tree")
	}

	result, diagnostics, code := runStagingCLI(t, "staging-reclaim", args...)
	if code != 0 || result.Reclaimed.Trees != 2 {
		t.Fatalf("reclaim %d %s %+v", code, diagnostics, result)
	}
	got, want := stagedNames(t, root), []string{live, partial, candidate}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) || slices.Contains(got, unused) {
		t.Fatalf("kept %v, want %v", got, want)
	}
}

func TestStagingReclaimBlocksOnUncertainReferences(t *testing.T) {
	for _, name := range []string{"unresolved row without a stage", "no journal named", "missing journal", "corrupt journal", "agent running", "unnamed candidate journal", "pending candidate"} {
		t.Run(name, func(t *testing.T) {
			root, state, store := historyDirectory(t), historyDirectory(t), historyDirectory(t)
			held, unused := oldStage(t, root), oldStage(t, root)
			rows := []deploymentRecord{stagedRow(1, "live", held, "succeeded", "complete")}
			switch name {
			case "unresolved row without a stage":
				rows[0] = stagedRow(1, "live", "", "unknown", "unknown")
			}
			if name != "missing journal" {
				raw := journalStatusFixture(t, 2, rows)
				if name == "corrupt journal" {
					raw = raw[:len(raw)-1]
				}
				writeJournalStatusFixture(t, state, raw)
			}
			args := []string{"--staging-root", root, "--state-dir", state, "--prepared-store", store}
			switch name {
			case "no journal named":
				args = []string{"--staging-root", root}
			case "agent running":
				history, err := openDeploymentHistory(state, operation.Digest("test target"), true)
				if err != nil {
					t.Fatal(err)
				}
				defer history.dir.Close()
			case "unnamed candidate journal":
				other := historyDirectory(t)
				raw, err := canonicalHistory(deploymentHistoryFile{Version: 2, Target: operation.Digest("test target"), Journal: strings.Repeat("9", 32), Rows: rows})
				if err != nil {
					t.Fatal(err)
				}
				writeJournalStatusFixture(t, other, raw)
				args[3] = other
				publishCandidate(t, store, held, time.Now())
			case "pending candidate":
				if err := os.WriteFile(filepath.Join(store, ".candidate-pending"), []byte("x"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			result, diagnostics, code := runStagingCLI(t, "staging-reclaim", args...)
			if code != 1 || len(result.Blocked) == 0 || result.Reclaimable.Trees != 0 || !strings.Contains(diagnostics, "nothing was removed") {
				t.Fatalf("not blocked: %d %s %+v", code, diagnostics, result)
			}
			if got := stagedNames(t, root); len(got) != 2 || !slices.Contains(got, unused) {
				t.Fatalf("removed while blocked: %v", got)
			}
		})
	}
}

func TestStagingCommandArguments(t *testing.T) {
	root := historyDirectory(t)
	oldStage(t, root)
	for name, args := range map[string][]string{
		"no journal choice":          {"--staging-root", root},
		"both choices":               {"--staging-root", root, "--no-journal", "--state-dir", root},
		"candidates without journal": {"--staging-root", root, "--no-journal", "--prepared-store", root},
		"short age":                  {"--staging-root", root, "--no-journal", "--min-age", "1m"},
	} {
		if _, _, code := runStagingCLI(t, "staging-reclaim", args...); code != 1 || len(stagedNames(t, root)) != 1 {
			t.Fatal(name)
		}
	}
	if result, diagnostics, code := runStagingCLI(t, "staging-reclaim", "--staging-root", root, "--no-journal"); code != 0 || result.Reclaimed.Trees != 1 {
		t.Fatal(diagnostics)
	}
}

func TestStagingUnresolvedRowProtectsOnlyItsStage(t *testing.T) {
	for _, outcome := range []string{"pending", "unknown"} {
		root, state := historyDirectory(t), historyDirectory(t)
		held, unused := oldStage(t, root), oldStage(t, root)
		writeJournalStatusFixture(t, state, journalStatusFixture(t, 2, []deploymentRecord{stagedRow(1, "demo", held, outcome, "unknown")}))
		result, diagnostics, code := runStagingCLI(t, "staging-reclaim", "--staging-root", root, "--state-dir", state)
		if code != 0 || result.Reclaimed.Trees != 1 {
			t.Fatal(outcome, diagnostics, result)
		}
		if got := stagedNames(t, root); !slices.Equal(got, []string{held}) || held == unused {
			t.Fatal(outcome, got)
		}
	}
}

func TestStagingRegisteredJournals(t *testing.T) {
	root, state := historyDirectory(t), historyDirectory(t)
	held := oldStage(t, root)
	oldStage(t, root)
	journal := writeJournalStatusFixture(t, state, journalStatusFixture(t, 2, []deploymentRecord{stagedRow(1, "demo", held, "succeeded", "complete")}))
	for range 2 {
		if err := registerJournal(root, state); err != nil {
			t.Fatal(err)
		}
	}
	// A receiver accepts the registry.
	fresh := oldStage(t, root)

	if _, _, code := runStagingCLI(t, "staging-reclaim", "--staging-root", root, "--no-journal"); code != 1 || len(stagedNames(t, root)) != 4 {
		t.Fatal("--no-journal overrode the registry")
	}
	if result, diagnostics, code := runStagingCLI(t, "staging-reclaim", "--staging-root", root); code != 0 || result.Reclaimed.Trees != 2 {
		t.Fatal(diagnostics, result)
	}
	if got := stagedNames(t, root); !slices.Equal(got, []string{".journals", held}) || held == fresh {
		t.Fatal(got)
	}

	forget := []string{"--staging-root", root, "--forget-journal", state}
	if _, diagnostics, code := runStagingCLI(t, "staging-reclaim", forget...); code != 1 || !strings.Contains(diagnostics, "still exists") {
		t.Fatal("forgot a readable journal", diagnostics)
	}
	if err := os.Remove(journal); err != nil {
		t.Fatal(err)
	}
	result, _, code := runStagingCLI(t, "staging-reclaim", "--staging-root", root)
	if code != 1 || len(result.Blocked) == 0 || !strings.Contains(result.Blocked[0], "--forget-journal") || len(stagedNames(t, root)) != 2 {
		t.Fatal("reclaimed despite a missing registered journal", result.Blocked)
	}
	if _, diagnostics, code := runStagingCLI(t, "staging-reclaim", forget...); code != 0 {
		t.Fatal(diagnostics)
	}
	if result, diagnostics, code := runStagingCLI(t, "staging-reclaim", "--staging-root", root, "--no-journal"); code != 0 || result.Reclaimed.Trees != 1 {
		t.Fatal(diagnostics, result)
	}
}

// A fresh agent's journal must be registered when it is created, even though
// another journal already is.
func TestStagingKeepsTheFirstOperationOfANewJournal(t *testing.T) {
	root, broker, state := historyDirectory(t), historyDirectory(t), historyDirectory(t)
	writeJournalStatusFixture(t, broker, journalStatusFixture(t, 2, []deploymentRecord{}))
	if err := registerJournal(root, broker); err != nil {
		t.Fatal(err)
	}
	history, err := openRegisteredHistory(root, state, operation.Digest("test target"), false)
	if err != nil {
		t.Fatal(err)
	}
	held := oldStage(t, root)
	oldStage(t, root)
	row := stagedRow(1, "demo", held, "succeeded", "complete")
	pending := row
	pending.State, pending.Effects, pending.OperationID, pending.Owned = "pending", "unknown", "", nil
	if err := errors.Join(history.reserve(pending, ""), history.finish(row.deploymentStatus, row.Owned), history.dir.Close()); err != nil {
		t.Fatal(err)
	}
	result, diagnostics, code := runStagingCLI(t, "staging-reclaim", "--staging-root", root)
	if code != 0 || result.Reclaimed.Trees != 1 {
		t.Fatal(diagnostics, result)
	}
	if got := stagedNames(t, root); !slices.Equal(got, []string{".journals", held}) {
		t.Fatal(got)
	}
}
