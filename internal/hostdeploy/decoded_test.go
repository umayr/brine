package hostdeploy

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/testutil"
)

// removing is a saved deploy that deleted expired snapshots of db: one it could
// not, and a restore beside it.
func removing(t *testing.T, s *Store, id, outcome string) *Record {
	t.Helper()
	r := removalRecord(t, id, 0, OutcomeSucceeded, []*agentapi.PlannedRemoval{{Service: "db", Snapshots: []*agentapi.RemovableSnapshot{{Id: "a1"}}}}, map[string]string{"a1": outcome})
	r.RequestID, r.Stack, r.StackID = NewRequestID(), "web", "web"
	r.Request = []byte(`{"removeSnapshots":true,"restore":{"db":"a0"},"acceptData":["cache"],"skipSnapshots":["cache"],"services":["db"]}`)
	testutil.OK(t, s.Save(r))
	return r
}

// removalStates are what a page reads of a stack's records.
func removalStates(t *testing.T, s *Store) []string {
	t.Helper()
	records, err := s.List("web")
	testutil.OK(t, err)
	var out []string
	for _, x := range StuckRemovals(records, "h") {
		out = append(out, x.State)
	}
	return out
}

// What was decoded of a record is of that version of its file only.
func TestDecodedRecordsFollowTheirFiles(t *testing.T) {
	t.Parallel()
	s := NewStore(t.TempDir())
	r := removing(t, s, "r1", "failed")
	path := filepath.Join(s.dir, "web", r.RequestID+".json")
	for range 2 {
		if got := removalStates(t, s); !slices.Equal(got, []string{"remove_failed"}) {
			t.Fatal(got)
		}
	}

	// Saved again with another result.
	saved, err := s.Load("web", r.RequestID)
	testutil.OK(t, err)
	saved.Result = removalRecord(t, "r1", 0, OutcomeSucceeded, nil, map[string]string{"a1": "unknown"}).Result
	// What the caller put in its copy is read before it is saved.
	if got := SnapshotResults(saved); len(got) != 1 || got[0].State != "remove_unknown" {
		t.Fatal(got)
	}
	saved.Request = []byte(`{"restore":{"db":"other"}}`)
	if saved.Restores()["db"] != "other" || saved.RemovesSnapshots() {
		t.Fatal(saved.Restores())
	}
	if got := removalStates(t, s); !slices.Equal(got, []string{"remove_failed"}) {
		t.Fatal("a caller's change was kept", got)
	}
	saved.Request = r.Request
	testutil.OK(t, s.Save(saved))
	if got := removalStates(t, s); !slices.Equal(got, []string{"remove_unknown"}) {
		t.Fatal(got)
	}

	// Changed by something else.
	data, err := os.ReadFile(path)
	testutil.OK(t, err)
	testutil.Write(t, path, "{")
	if _, err := s.List("web"); !errors.Is(err, ErrUnreadable) {
		t.Fatal(err)
	}
	testutil.Write(t, path, string(data))
	if got := removalStates(t, s); !slices.Equal(got, []string{"remove_unknown"}) {
		t.Fatal(got)
	}

	// Removed.
	testutil.OK(t, os.Remove(path))
	if got := removalStates(t, s); got != nil {
		t.Fatal(got)
	}
	if _, err := s.Load("web", r.RequestID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

// Each caller gets its own of what is kept, and a record is decoded once.
func TestARecordIsDecodedOnce(t *testing.T) {
	s := NewStore(t.TempDir())
	r := removing(t, s, "r1", "failed")
	load := func() *Record {
		t.Helper()
		rec, err := s.Load("web", r.RequestID)
		testutil.OK(t, err)
		return rec
	}
	// A restart is one that names its services.
	first := load()
	first.Action = ActionRestart
	SnapshotResults(first)[0].State = "changed by a caller"
	first.Restores()["db"] = "changed"
	first.Accepts()[0], first.Skips()[0], first.Services()[0] = "changed", "changed", "changed"
	SnapshotResults(first)[0].State = "changed by another"
	again := load()
	again.Action = ActionRestart
	if got := SnapshotResults(again)[0].State; got != "remove_failed" || again.Restores()["db"] != "a0" || again.Accepts()[0] != "cache" || again.Skips()[0] != "cache" || again.Services()[0] != "db" {
		t.Fatal("a caller's change was kept:", got, again.Restores(), again.Accepts(), again.Skips(), again.Services())
	}
	StuckRemovals([]*Record{again}, "h")
	DataUnknown([]*Record{again}, "h")
	// Decoding one of the three takes some hundred allocations.
	if n := testing.AllocsPerRun(20, func() {
		rec := load()
		StuckRemovals([]*Record{rec}, "h")
		DataUnknown([]*Record{rec}, "h")
	}); n > 30 {
		t.Errorf("%.0f allocations to read a record that was read before", n)
	}
}
