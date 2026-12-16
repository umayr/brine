package targetregistry

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testdata/origin-main-mixed.json was written by the registry code of the
// release that still supported SSH (origin/main at 0227660): a throwaway test
// there called Registry.Add for [https-a, ssh-box, https-b] with a commit
// observer that returned event heads evt-1..evt-3, then copied targets.json.
// It is committed byte for byte. HTTPS entries carry every SSH-era key as a
// zero value; history incarnations are the random ones that release assigned.
const upgradeFixture = "testdata/origin-main-mixed.json"

func installFixture(t *testing.T) (*Registry, string, []byte) {
	t.Helper()
	b, err := os.ReadFile(upgradeFixture)
	if err != nil {
		t.Fatal(err)
	}
	r := registry(t)
	path := filepath.Join(r.dir, "targets.json")
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	return r, path, b
}

func fileIDs(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var w struct {
		Targets []struct {
			ID string `json:"id"`
		} `json:"targets"`
	}
	if err := json.Unmarshal(b, &w); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, e := range w.Targets {
		ids = append(ids, e.ID)
	}
	return ids
}

func TestRegistryWrittenByPreviousReleaseLoads(t *testing.T) {
	r, path, orig := installFixture(t)
	ctx := context.Background()
	targets, err := r.ListContext(ctx)
	if err != nil || len(targets) != 2 || targets[0].ID != "https-a" || targets[1].ID != "https-b" {
		t.Fatalf("HTTPS targets: %+v %v", targets, err)
	}
	if want := syntheticHistoryTarget("https-a"); targets[0] != want {
		t.Fatalf("HTTPS record changed: %+v", targets[0])
	}
	legacy, err := r.ListLegacy(ctx)
	if err != nil || len(legacy) != 1 || legacy[0].ID != "ssh-box" {
		t.Fatalf("legacy: %+v %v", legacy, err)
	}
	for _, id := range []string{"https-a", "https-b"} {
		rec, incarnation, lease, err := r.AcquireHistoryRead(ctx, id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if rec.ID != id || incarnation == (HistoryIncarnation{}) || len(hex.EncodeToString(incarnation[:])) != 32 {
			t.Fatalf("%s incarnation: %x", id, incarnation)
		}
		lease.Close()
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(orig, after) {
		t.Fatal("read rewrote the registry")
	}
}

func TestUpgradePathPairForgetReload(t *testing.T) {
	r, path, orig := installFixture(t)
	ctx := context.Background()
	var events []CommitChange
	heads := []string{}
	r.SetCommitObserver(func(_ context.Context, head string, c []CommitChange) (CommitReceipt, error) {
		heads = append(heads, head)
		events = append(events, c...)
		return CommitReceipt{ID: "evt-next-" + string(rune('0'+len(heads))), Done: func(error) {}}, nil
	})
	paired := syntheticHistoryTarget("https-c")
	if err := r.AddContext(ctx, paired, paired); err != nil {
		t.Fatal(err)
	}
	if err := r.ForgetHTTPS(ctx, "https-a"); err != nil {
		t.Fatal(err)
	}
	if len(heads) != 2 || heads[0] != "evt-3" || len(events) != 2 || events[0].After == nil || events[0].After.ID != "https-c" || events[1].Before == nil || events[1].Before.ID != "https-a" {
		t.Fatalf("commit observer saw heads=%v events=%+v", heads, events)
	}
	// Reload from disk with a fresh handle.
	fresh, err := Open(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	targets, err := fresh.ListContext(ctx)
	if err != nil || len(targets) != 2 || targets[0].ID != "https-b" || targets[1].ID != "https-c" {
		t.Fatalf("after reload: %+v %v", targets, err)
	}
	if _, err := fresh.GetContext(ctx, "https-a"); err == nil {
		t.Fatal("forgotten target reloaded")
	}
	legacy, err := fresh.ListLegacy(ctx)
	if err != nil || len(legacy) != 1 || legacy[0].ID != "ssh-box" || !bytes.Equal(legacy[0].raw, mustEntry(t, orig, "ssh-box")) {
		t.Fatalf("legacy after reload: %+v %v", legacy, err)
	}
	// File order is kept; the new target is last.
	if got := strings.Join(fileIDs(t, path), ","); got != "ssh-box,https-b,https-c" {
		t.Fatalf("order %s", got)
	}
	// History incarnations: the untouched one is unchanged, the forgotten one is gone,
	// the new one exists.
	var w struct {
		H map[string]string `json:"history_incarnations"`
	}
	b, _ := os.ReadFile(path)
	if err := json.Unmarshal(b, &w); err != nil || len(w.H) != 2 || w.H["https-b"] != "2cc858dfe525567344f6fb4d7201fe86" || w.H["https-c"] == "" {
		t.Fatalf("incarnations: %v %v", w.H, err)
	}
	// HTTPS entries keep the previous release's shape so a rollback still loads.
	if !bytes.Contains(b, []byte(`"reveal_key_fingerprint": ""`)) {
		t.Fatalf("HTTPS entry shape changed:\n%s", b)
	}
}

func TestMixedOrderIsPreservedOnSave(t *testing.T) {
	r, path, _ := installFixture(t)
	ctx := context.Background()
	extra := syntheticHistoryTarget("https-z")
	if err := r.AddContext(ctx, extra, extra); err != nil {
		t.Fatal(err)
	}
	if err := r.ForgetHTTPS(ctx, "https-z"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fileIDs(t, path), ","); got != "https-a,ssh-box,https-b" {
		t.Fatalf("order %s", got)
	}
}

func TestSSHFieldsOnHTTPSEntryFailClosed(t *testing.T) {
	for name, edit := range map[string][2]string{
		"port":       {`"port": 0`, `"port": 22`},
		"host":       {`"host": ""`, `"host": "h.example"`},
		"generation": {`"generation": 0`, `"generation": 1`},
		"reveal key": {`"reveal_key_fingerprint": ""`, `"reveal_key_fingerprint": "SHA256:x"`},
	} {
		t.Run(name, func(t *testing.T) {
			r, path, orig := installFixture(t)
			bad := strings.Replace(string(orig), edit[0], edit[1], 1)
			if bad == string(orig) {
				t.Fatal("edit did not apply")
			}
			if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := r.ListContext(context.Background()); err == nil {
				t.Fatal("accepted an HTTPS entry with SSH fields")
			}
			extra := syntheticHistoryTarget("https-z")
			if err := r.Add(extra, extra); err == nil {
				t.Fatal("wrote over an unreadable registry")
			}
		})
	}
}

func TestCompactHTTPSEntryStillLoads(t *testing.T) {
	r := registry(t)
	ctx := context.Background()
	row := syntheticHistoryTarget("https-a")
	if err := r.AddContext(ctx, row, row); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(row)
	var w wireDisk
	raw, _ := os.ReadFile(filepath.Join(r.dir, "targets.json"))
	if err := json.Unmarshal(raw, &w); err != nil {
		t.Fatal(err)
	}
	w.Targets = []json.RawMessage{b}
	out, _ := json.MarshalIndent(w, "", "  ")
	if err := os.WriteFile(filepath.Join(r.dir, "targets.json"), append(out, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := r.GetContext(ctx, "https-a"); err != nil || got != row {
		t.Fatal(got, err)
	}
}

func mustEntry(t *testing.T, file []byte, id string) []byte {
	t.Helper()
	var w wireDisk
	if err := json.Unmarshal(file, &w); err != nil {
		t.Fatal(err)
	}
	for _, e := range w.Targets {
		var v struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(e, &v) == nil && v.ID == id {
			return e
		}
	}
	t.Fatalf("no entry %s", id)
	return nil
}
