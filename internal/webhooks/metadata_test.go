package webhooks

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

func TestMetadataRecoveryRequiresReadableExactIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	ep := subscribe(t, s, "stack.updated")
	event := testEvent("unused")
	event.Type = "stack.updated"
	event.Stack.ID = "stack_example"
	id, e := s.BeginMetadataMutation(ctx, "example", "stack_example", "old_head", "write", []Event{event})
	if e != nil {
		t.Fatal(e)
	}
	readable := false
	observation := MetadataObservation{Exists: true, StackID: "stack_example", Head: id}
	s.cfg.ObserveMetadata = func(context.Context, string) (MetadataObservation, error) {
		if !readable {
			return MetadataObservation{}, errors.New("unreadable state")
		}
		return observation, nil
	}
	testutil.OK(t, s.ReconcileMetadata(ctx))
	ds, _ := s.Deliveries(ctx, ep.ID)
	if len(ds) != 0 {
		t.Fatal("unreadable metadata became committed or empty")
	}
	readable = true
	observation.StackID = "another-stack"
	s.ReconcileMetadata(ctx)
	ds, _ = s.Deliveries(ctx, ep.ID)
	if len(ds) != 0 {
		t.Fatal("wrong incarnation confirmed mutation")
	}
	observation.StackID = "stack_example"
	for i := 0; i < 2; i++ {
		testutil.OK(t, s.ReconcileMetadata(ctx))
	}
	ds, _ = s.Deliveries(ctx, ep.ID)
	if len(ds) != 1 || ds[0].Event.Reason != "reconciled_metadata_commit" {
		t.Fatal("exact commit marker not reconciled once", ds)
	}
}
func TestMetadataPredecessorClosesCallbackWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	event := testEvent("unused")
	event.Type = "stack.updated"
	event.Stack.ID = "stack_example"
	id, e := s.BeginMetadataMutation(ctx, "example", "stack_example", "", "write", []Event{event})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.BeginMetadataMutation(ctx, "example", "stack_example", "wrong_head", "write", []Event{event}); !errors.Is(e, ErrConflict) {
		t.Fatal("unconfirmed intent silently overwritten", e)
	}
	if _, e = s.BeginMetadataMutation(ctx, "example", "different_incarnation", id, "write", []Event{event}); !errors.Is(e, ErrConflict) {
		t.Fatal("cross-scope head confirmed prior intent", e)
	}
	if _, e = s.BeginMetadataMutation(ctx, "example", "stack_example", id, "write", []Event{event}); e != nil {
		t.Fatal("proven predecessor not acknowledged", e)
	}
}
func TestMetadataDeleteNeedsConfirmedAbsence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	ep := subscribe(t, s, "stack.deleted")
	event := testEvent("unused")
	event.Type = "stack.deleted"
	event.Stack.ID = "stack_example"
	s.BeginMetadataMutation(ctx, "example", "stack_example", "old_head", "delete", []Event{event})
	absent := false
	s.cfg.ObserveMetadata = func(context.Context, string) (MetadataObservation, error) {
		if !absent {
			return MetadataObservation{}, errors.New("missing metadata in existing directory")
		}
		return MetadataObservation{Exists: false}, nil
	}
	s.ReconcileMetadata(ctx)
	ds, _ := s.Deliveries(ctx, ep.ID)
	if len(ds) != 0 {
		t.Fatal("unreadable treated as deleted")
	}
	absent = true
	s.ReconcileMetadata(ctx)
	ds, _ = s.Deliveries(ctx, ep.ID)
	if len(ds) != 1 {
		t.Fatal("confirmed deletion lost")
	}
}

func TestUnreadableMetadataDoesNotStarveRecoverableCommits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	ep := subscribe(t, s, "stack.updated")
	now := s.now()
	head := ""
	for i := 0; i < 101; i++ {
		at := now.Add(time.Duration(i) * time.Millisecond)
		s.now = func() time.Time { return at }
		name, sid := fmt.Sprintf("m%03d", i), fmt.Sprintf("stack_%03d", i)
		id, e := s.BeginMetadataMutation(ctx, name, sid, "", "write", []Event{{Type: "stack.updated", Stack: Resource{ID: sid, Name: name}}})
		if e != nil {
			t.Fatal(e)
		}
		if i == 100 {
			head = id
		}
	}
	s.now = func() time.Time { return now.Add(time.Hour) }
	s.cfg.ObserveMetadata = func(_ context.Context, name string) (MetadataObservation, error) {
		if name != "m100" {
			return MetadataObservation{}, errors.New("unreadable")
		}
		return MetadataObservation{Exists: true, StackID: "stack_100", Head: head}, nil
	}
	for i := 0; i < 2; i++ {
		testutil.OK(t, s.ReconcileMetadata(ctx))
	}
	ds, _ := s.Deliveries(ctx, ep.ID)
	if len(ds) != 1 || ds[0].Event.Stack.ID != "stack_100" {
		t.Fatal("older unreadable records starved authoritative recovery", ds)
	}
}

func TestMetadataRecoveryPreservesEventReasonAndReclaimsTerminalJournal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	ep := subscribe(t, s, "stack.updated")
	event := Event{Type: "stack.updated", Stack: Resource{ID: "stack_example", Name: "example"}, Reason: "its_own_reason"}
	id, e := s.BeginMetadataMutation(ctx, "example", "stack_example", "", "write", []Event{event})
	if e != nil {
		t.Fatal(e)
	}
	s.cfg.ObserveMetadata = func(context.Context, string) (MetadataObservation, error) {
		return MetadataObservation{Exists: true, StackID: "stack_example", Head: id}, nil
	}
	testutil.OK(t, s.ReconcileMetadata(ctx))
	ds, _ := s.Deliveries(ctx, ep.ID)
	if len(ds) != 1 || ds[0].Event.Reason != "its_own_reason" || !ds[0].Event.Reconciled {
		t.Fatal("recovery overwrote the reason", ds)
	}
	if _, e = s.BeginMetadataMutation(ctx, "example", "stack_example", id, "write", []Event{event}); e != nil {
		t.Fatal(e)
	}
	var count int
	if e = s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM metadata_mutations").Scan(&count); e != nil || count != 1 {
		t.Fatal("published journal rows retained against active mutation capacity", count, e)
	}
	ds, _ = s.Deliveries(ctx, ep.ID)
	if len(ds) != 1 {
		t.Fatal("journal reclamation removed immutable delivery evidence")
	}
}
