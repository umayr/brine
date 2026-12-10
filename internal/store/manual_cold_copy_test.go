package store

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

// Synthetic offline custody check for Brine's own recovery ledger. A copy of
// this ledger preserves Brine's remembered original requests only; it is not
// a Dill journal and cannot settle or replay any request.
func coldCopyIntent(stack, request, mode string) ManualDeploymentIntent {
	h := func(c string, n int) string { return strings.Repeat(c, n) }
	return ManualDeploymentIntent{Host: "demo", Target: h("a", 64), Stack: stack, Mode: mode, Request: request,
		PriorRequest: h("c", 32), Journal: h("d", 32), Selection: "sha256:" + h("b", 64)}
}

func copyManualArtifacts(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Mkdir(filepath.Join(to, manualIntentAnchor), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{manualIntentSidecar, manualIntentFile} {
		raw, err := os.ReadFile(filepath.Join(from, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(to, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestManualIntentLedgerColdCopy(t *testing.T) {
	root := t.TempDir()
	source, err := NewFSStore(root)
	if err != nil {
		t.Fatal(err)
	}
	unresolved := coldCopyIntent("alpha", strings.Repeat("1", 32), "stop")
	settled := coldCopyIntent("beta", strings.Repeat("2", 32), "stop")
	for _, i := range []ManualDeploymentIntent{unresolved, settled} {
		if err := source.SaveManualIntent(i); err != nil {
			t.Fatal(err)
		}
	}
	if err := source.ResolveManualIntent(settled); err != nil {
		t.Fatal(err)
	}
	original, err := source.ListManualIntents()
	if err != nil || len(original) != 2 {
		t.Fatal("source ledger unavailable", err)
	}
	before, err := os.ReadFile(filepath.Join(root, manualIntentFile))
	if err != nil {
		t.Fatal(err)
	}

	t.Run("complete cold copy preserves original intents and fences the stack", func(t *testing.T) {
		copyRoot := t.TempDir()
		copyManualArtifacts(t, root, copyRoot)
		restored, err := NewFSStore(copyRoot)
		if err != nil {
			t.Fatal(err)
		}
		got, err := restored.ListManualIntents()
		if err != nil || !reflect.DeepEqual(got, original) {
			t.Fatalf("cold copy changed or lost intents: %v %+v", err, got)
		}
		exact, err := restored.GetManualIntent(unresolved.Request)
		if err != nil || exact.Resolved || exact.Selection != unresolved.Selection || exact.Journal != unresolved.Journal || exact.PriorRequest != unresolved.PriorRequest {
			t.Fatal("exact unresolved request was not preserved", err)
		}
		// A different request for the unresolved stack remains fenced after restore.
		next := coldCopyIntent("alpha", strings.Repeat("3", 32), "stop")
		if restored.SaveManualIntent(next) == nil {
			t.Fatal("restored ledger permitted a replacement while the original is unresolved")
		}
		after, err := os.ReadFile(filepath.Join(copyRoot, manualIntentFile))
		if err != nil || !bytes.Equal(after, before) {
			t.Fatal("rejected save changed the restored ledger")
		}
		sourceInode, copyInode := inode(t, filepath.Join(root, manualIntentFile)), inode(t, filepath.Join(copyRoot, manualIntentFile))
		if sourceInode == copyInode {
			t.Fatal("copy is not an independent file")
		}
	})

	t.Run("source is unchanged by reading the copy", func(t *testing.T) {
		now, err := os.ReadFile(filepath.Join(root, manualIntentFile))
		if err != nil || !bytes.Equal(now, before) {
			t.Fatal("source ledger changed")
		}
	})

	t.Run("copy without its provision sidecar is refused once and never reads as empty", func(t *testing.T) {
		copyRoot := t.TempDir()
		copyManualArtifacts(t, root, copyRoot)
		if err := os.Remove(filepath.Join(copyRoot, manualIntentSidecar)); err != nil {
			t.Fatal(err)
		}
		restored, err := NewFSStore(copyRoot)
		if err != nil {
			t.Fatal(err)
		}
		if rows, err := restored.ListManualIntents(); err == nil {
			t.Fatalf("copy lacking its provision marker was accepted as %d rows", len(rows))
		}
		// The refused access may recreate only the empty marker. The intact
		// ledger bytes are untouched and then read back exactly, never as empty.
		after, err := os.ReadFile(filepath.Join(copyRoot, manualIntentFile))
		if err != nil || !bytes.Equal(after, before) {
			t.Fatal("refused access changed the copied ledger")
		}
		rows, err := restored.ListManualIntents()
		if err != nil || !reflect.DeepEqual(rows, original) {
			t.Fatalf("later read did not return exactly the original intents: %v %+v", err, rows)
		}
	})

	for _, tc := range []struct {
		name   string
		break_ func(t *testing.T, dir string)
	}{
		{"populated copy without its ledger", func(t *testing.T, d string) { os.Remove(filepath.Join(d, manualIntentFile)) }},
		{"truncated ledger", func(t *testing.T, d string) {
			p := filepath.Join(d, manualIntentFile)
			raw, _ := os.ReadFile(p)
			os.WriteFile(p, raw[:len(raw)/2], 0600)
		}},
		{"ledger readable by others", func(t *testing.T, d string) { os.Chmod(filepath.Join(d, manualIntentFile), 0644) }},
		{"sidecar readable by others", func(t *testing.T, d string) { os.Chmod(filepath.Join(d, manualIntentSidecar), 0666) }},
		{"ledger replaced by a symlink", func(t *testing.T, d string) {
			p := filepath.Join(d, manualIntentFile)
			os.Rename(p, p+".real")
			os.Symlink(p+".real", p)
		}},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			copyRoot := t.TempDir()
			copyManualArtifacts(t, root, copyRoot)
			tc.break_(t, copyRoot)
			restored, err := NewFSStore(copyRoot)
			if err != nil {
				t.Fatal(err)
			}
			if rows, err := restored.ListManualIntents(); err == nil {
				t.Fatalf("damaged cold copy was accepted as %d rows", len(rows))
			}
			// A refused lookup must not initialize an empty ledger or erase the evidence.
			if restored.SaveManualIntent(coldCopyIntent("gamma", strings.Repeat("4", 32), "stop")) == nil {
				t.Fatal("damaged cold copy admitted a new request")
			}
		})
	}
}

func inode(t *testing.T, path string) uint64 {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Sys().(*syscall.Stat_t).Ino
}
