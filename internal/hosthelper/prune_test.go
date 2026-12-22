//go:build linux || darwin

package hosthelper

import (
	"context"
	"io"
	"log"
	"os"
	"testing"
	"time"
)

func (f *fixture) prune() (Pruned, error) {
	return prune(f.config, f.dir, 90*24*time.Hour, log.New(io.Discard, "", 0))
}

func (f *fixture) age(path string) {
	f.t.Helper()
	old := time.Now().Add(-91 * 24 * time.Hour)
	f.must(os.Chtimes(path, old, old))
}

// Prune runs beside the helper here.
func TestPruneRemovesOnlyOldSettledRecords(t *testing.T) {
	f := newFixture(t)
	f.script("x", "exit 0", nil)
	s, c := f.start()

	removed := map[string]State{"a": Succeeded, "b": Failed, "c": Stopped, "d": NotStarted}
	kept := map[string]State{"e": Running, "f": Unknown, "g": "success"}
	for name, states := range map[string]map[string]State{"old": removed, "kept": kept} {
		for id, state := range states {
			rec := record{Request: request(name+id, "x"), State: state}
			f.must(s.write(rec))
			f.age(s.recordPath(rec.RunID))
		}
	}
	recent := record{Request: request("recent", "x"), State: Succeeded}
	f.must(s.write(recent))
	broken := s.recordPath("run-broken-0000")
	other := s.recordPath("run-other-0000")
	link := s.recordPath("run-link-0000")
	f.must(os.WriteFile(broken, []byte("{"), 0o600))
	f.must(os.WriteFile(other, []byte(`{"run_id":"run-recent-0000","state":"succeeded"}`), 0o600))
	f.must(os.Symlink(s.recordPath(recent.RunID), link))
	writing := s.runs() + "/tmp-1"
	f.must(os.WriteFile(writing, nil, 0o600))
	for _, path := range []string{broken, other, writing} {
		f.age(path)
	}

	// The helper has counted up to its limit.
	ctx := context.Background()
	s.mu.Lock()
	s.records, s.maxRecords = 11, 11
	s.mu.Unlock()
	out, err := c.Run(ctx, request("full", "x"))
	wantRefused(t, out, err)

	n, err := f.prune()
	f.must(err)
	// "g" has a state from no version of the helper.
	if (n != Pruned{Removed: 4, Recent: 1, Unsettled: 2, Unreadable: 4}) {
		t.Errorf("%+v", n)
	}
	gone := func(path string) bool { _, err := os.Lstat(path); return os.IsNotExist(err) }
	for id := range removed {
		if path := s.recordPath(request("old"+id, "x").RunID); !gone(path) {
			t.Errorf("kept %s", path)
		}
	}
	keep := []string{s.recordPath(recent.RunID), broken, other, link, writing}
	for id := range kept {
		keep = append(keep, s.recordPath(request("kept"+id, "x").RunID))
	}
	for _, path := range keep {
		if gone(path) {
			t.Errorf("removed %s", path)
		}
	}
	// The room is used without a restart.
	out, err = c.Run(ctx, request("room", "x"))
	want(t, out, err, Succeeded)
}

func TestPruneNeedsTheHelpersUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("only root can give a folder away")
	}
	f := newFixture(t)
	f.script("x", "exit 0", nil)
	s, _ := f.start()
	rec := record{Request: request("old", "x"), State: Succeeded}
	f.must(s.write(rec))
	f.age(s.recordPath(rec.RunID))
	f.must(os.Chown(f.path("state"), 1000, 1000))
	if n, err := f.prune(); err == nil {
		t.Errorf("pruned another user's records: %+v", n)
	}
	if _, err := s.read(rec.RunID); err != nil {
		t.Error(err)
	}
}

func TestParseAge(t *testing.T) {
	for in, want := range map[string]time.Duration{"90d": 90 * 24 * time.Hour, "36h": 36 * time.Hour} {
		if got, err := ParseAge(in); err != nil || got != want {
			t.Errorf("%s: %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "90", "0d", "-1d", "1.5d", "-2h", "999999d", "d"} {
		if got, err := ParseAge(in); err == nil {
			t.Errorf("%q: %v", in, got)
		}
	}
}
