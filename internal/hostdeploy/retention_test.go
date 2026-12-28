package hostdeploy

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/testutil"
)

// history saves a stack's records, one a minute, and names each by its number.
type history struct {
	t *testing.T
	s *Service
	n int
}

func (h *history) add(action Action, outcome Outcome, edit ...func(*Record)) *Record {
	h.t.Helper()
	h.n++
	r := &Record{
		RequestID: fmt.Sprintf("%032x", h.n), Stack: "web", StackID: "web", Host: "h1", Action: action,
		CreatedAt: time.Unix(int64(h.n)*60, 0).UTC(), State: StateRecorded, Outcome: outcome,
		SnapshotID: fmt.Sprintf("copy%d", h.n),
		Request:    encode(&agentapi.DeployRequest{}), Plan: encode(&agentapi.DeployPlan{}),
	}
	for _, f := range edit {
		f(r)
	}
	if err := h.s.Store.Save(r); err != nil {
		h.t.Fatal(err)
	}
	return r
}

// jobs adds resolved records that say nothing about what runs.
func (h *history) jobs(n int) {
	for range n {
		h.add(ActionJob, OutcomeSucceeded)
	}
}

func encode(m proto.Message) []byte {
	data, err := protojson.Marshal(m)
	if err != nil {
		panic(err)
	}
	return data
}

func pruned(t *testing.T, s *Service) []string {
	t.Helper()
	testutil.OK(t, s.prune(context.Background(), "web"))
	all, err := s.Store.List("web")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range all {
		ids = append(ids, r.RequestID)
	}
	return ids
}

func has(ids []string, r *Record) bool { return slices.Contains(ids, r.RequestID) }

func TestPruneKeepsTheNewestAndWhatIsUnresolved(t *testing.T) {
	t.Parallel()
	s, _ := setup(t, newFake())
	h := &history{t: t, s: s}
	old := h.add(ActionJob, OutcomeSucceeded)
	sending := h.add(ActionUp, "", func(r *Record) { r.State = StateSending })
	running := h.add(ActionUp, OutcomeRunning)
	unknown := h.add(ActionUp, OutcomeUnknown)
	reviewed := h.add(ActionUp, "", func(r *Record) { r.State = StateReviewed })
	acknowledged := h.add(ActionJob, OutcomeUnknown, func(r *Record) { r.Acknowledged = true })
	h.jobs(keptRecords)
	ids := pruned(t, s)
	for _, r := range []*Record{sending, running, unknown, reviewed} {
		if !has(ids, r) {
			t.Errorf("removed an unresolved or reviewed record %s %s", r.State, r.Outcome)
		}
	}
	if has(ids, old) || has(ids, acknowledged) {
		t.Error("kept an old resolved record")
	}
}

// The deploy that is live, what it was made from, and the last removal are kept
// however many newer records there are.
func TestPruneKeepsWhatIsLive(t *testing.T) {
	t.Parallel()
	s, _ := setup(t, newFake())
	h := &history{t: t, s: s}
	older := h.add(ActionUp, OutcomeSucceeded)
	base := h.add(ActionUp, OutcomeSucceeded)
	down := h.add(ActionDown, OutcomeSucceeded)
	live := h.add(ActionUp, OutcomeSucceeded, func(r *Record) { r.Base = base.RequestID })
	failed := h.add(ActionUp, OutcomeFailed)
	elsewhere := h.add(ActionUp, OutcomeSucceeded, func(r *Record) { r.Host = "h2" })
	h.jobs(keptRecords)
	ids := pruned(t, s)
	for name, r := range map[string]*Record{"live": live, "base": base, "removal": down, "last failed": failed, "another host": elsewhere} {
		if !has(ids, r) {
			t.Error("removed", name)
		}
	}
	if has(ids, older) {
		t.Error("kept a superseded deploy")
	}
}

func TestPruneKeepsRecordsThatSavedData(t *testing.T) {
	t.Parallel()
	saved := func(r *Record) {
		r.Plan = encode(&agentapi.DeployPlan{Snapshots: []*agentapi.PlannedSnapshot{{Service: "db"}}})
	}
	f := newFake()
	s, _ := setup(t, f)
	h := &history{t: t, s: s}
	held := h.add(ActionUp, OutcomeSucceeded, saved)
	gone := h.add(ActionUp, OutcomeSucceeded, saved)
	deleted := h.add(ActionUp, OutcomeSucceeded, saved)
	h.add(ActionUp, OutcomeSucceeded)
	h.jobs(keptRecords)

	// A host that cannot be read keeps every record that may have saved.
	if ids := pruned(t, s); !has(ids, held) || !has(ids, gone) || !has(ids, deleted) {
		t.Fatal("removed a record while the host's snapshots were unknown")
	}
	f.saved = []*agentapi.DataSnapshot{
		{Id: "a", RequestId: held.RequestID, State: "expired"},
		{Id: "b", RequestId: deleted.RequestID, State: "removed"},
	}
	if ids := pruned(t, s); !has(ids, held) || has(ids, gone) || has(ids, deleted) {
		t.Fatal(ids)
	}
}

// An old success can be what ended an unknown restore: without it the older
// restore would say the data is unknown again.
func TestPruneNeverChangesWhatTheRecordsSay(t *testing.T) {
	t.Parallel()
	f := newFake()
	s, _ := setup(t, f)
	h := &history{t: t, s: s}
	restore := func(r *Record) {
		r.Request = encode(&agentapi.DeployRequest{Restore: map[string]string{"db": "a"}})
		r.Plan = encode(&agentapi.DeployPlan{Snapshots: []*agentapi.PlannedSnapshot{{Service: "db"}}})
	}
	failed := h.add(ActionUp, OutcomeFailed, restore)
	ended := h.add(ActionStart, OutcomeSucceeded, func(r *Record) {
		r.Request = encode(&agentapi.DeployRequest{AcceptData: []string{"db"}})
	})
	h.jobs(keptRecords)
	// The failed restore saved a safety copy, so it stays.
	f.saved = []*agentapi.DataSnapshot{{Id: "s", RequestId: failed.RequestID, State: "saved"}}
	ids := pruned(t, s)
	if !has(ids, failed) || !has(ids, ended) {
		t.Fatal(ids)
	}
}

func TestAnUnreadableRecordIsNamedKeepsEverythingAndBlocks(t *testing.T) {
	t.Parallel()
	s, in := setup(t, newFake())
	h := &history{t: t, s: s}
	h.jobs(keptRecords + 1)
	bad := filepath.Join(s.Store.dir, "web", strings.Repeat("f", 32)+".json")
	testutil.Write(t, bad, "{")
	all, err := s.Store.List("web")
	var named *UnreadableError
	if !errors.As(err, &named) || !errors.Is(err, ErrUnreadable) || len(all) != keptRecords+1 {
		t.Fatal(len(all), err)
	}
	if len(named.Files) != 1 || !strings.HasSuffix(named.Files[0], filepath.Join("web", filepath.Base(bad))) {
		t.Fatal(named.Files)
	}
	if err := s.prune(context.Background(), "web"); !errors.Is(err, ErrUnreadable) {
		t.Fatal(err)
	}
	if left, _ := s.Store.List("web"); len(left) != keptRecords+1 {
		t.Fatal("removed records beside an unreadable one")
	}
	if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrUnreadable) {
		t.Fatal(err)
	}
}

// A record read once is read again when its file changes.
func TestListSeesAChangedFile(t *testing.T) {
	t.Parallel()
	s, _ := setup(t, newFake())
	h := &history{t: t, s: s}
	r := h.add(ActionUp, OutcomeSucceeded)
	first, err := s.Store.List("web")
	if err != nil {
		t.Fatal(err)
	}
	first[0].Outcome = "changed by a caller"
	if again, _ := s.Store.List("web"); again[0].Outcome != OutcomeSucceeded {
		t.Fatal("a caller's change was kept")
	}
	testutil.Write(t, filepath.Join(s.Store.dir, "web", r.RequestID+".json"), "{")
	if _, err := s.Store.List("web"); !errors.Is(err, ErrUnreadable) {
		t.Fatal(err)
	}
}

// After a deploy that succeeded the copies no record uses go, never the current
// one or one a request uses; one that fails to go changes nothing and is tried
// again after the next.
func TestDeployRemovesUnusedProjectCopies(t *testing.T) {
	t.Parallel()
	f := newFake()
	s, in := setup(t, f)
	f.copies = []*agentapi.Snapshot{
		{SnapshotId: "stale", Stack: "web"},
		{SnapshotId: "live", Stack: "web", Current: true},
		{SnapshotId: "busy", Stack: "web", InUseBy: []string{"r"}},
		{SnapshotId: "copy1", Stack: "web"},
		{SnapshotId: "theirs", Stack: "other"},
	}
	(&history{t: t, s: s}).add(ActionUp, OutcomeSucceeded)
	deploy := func(outcome Outcome) *Record {
		t.Helper()
		f.apply = &applyStream{msgs: []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: &agentapi.DeployResult{Outcome: string(outcome)}}}}}
		rec, err := s.Plan(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		run, err := s.Apply(context.Background(), applyIn(rec, in))
		if err != nil {
			t.Fatal(err)
		}
		wait(t, run)
		saved, err := s.Store.Load("web", rec.RequestID)
		if err != nil || saved.Outcome != outcome {
			t.Fatal(saved, err)
		}
		return saved
	}
	deploy(OutcomeFailed)
	if len(f.removed) != 0 {
		t.Fatal("removed after a deploy that failed", f.removed)
	}
	f.removeErr = errors.New("busy")
	deploy(OutcomeSucceeded)
	f.removeErr = nil
	deploy(OutcomeSucceeded)
	if !slices.Equal(f.removed, []string{"stale"}) {
		t.Fatal(f.removed)
	}
}
