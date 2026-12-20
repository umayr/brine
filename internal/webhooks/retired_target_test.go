package webhooks

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A trigger an earlier release bound to an HTTPS target can only be deleted:
// its secret is not rotated, it is not changed or rebound, none is created,
// and a request for it says why it was refused.
func TestRetiredTargetTriggerCanOnlyBeDeleted(t *testing.T) {
	ctx := context.Background()
	s := testService(t, 10)
	retired := RetiredTargetPrefix + strings.Repeat("a", 64)
	if _, _, e := s.SaveTrigger(ctx, Trigger{Name: "Old", StackID: "example", TargetID: retired, Action: "plan"}); !errors.Is(e, ErrTargetRetired) {
		t.Fatalf("created one: %v", e)
	}
	tr, key := testTrigger(t, s)
	tr.TargetID = retired
	if _, e := s.db.Exec("UPDATE triggers SET config=? WHERE id=?", marshal(tr), tr.ID); e != nil {
		t.Fatal(e)
	}
	if _, e := s.RotateTriggerSecret(ctx, tr.ID, tr.Version); !errors.Is(e, ErrTargetRetired) {
		t.Fatalf("rotated: %v", e)
	}
	for name, change := range map[string]func(*Trigger){
		"disable": func(t *Trigger) { t.Enabled = false },
		"rename":  func(t *Trigger) { t.Name = "Renamed" },
		"rebind":  func(t *Trigger) { t.TargetID = "local" },
	} {
		next := tr
		change(&next)
		if _, _, e := s.SaveTrigger(ctx, next); !errors.Is(e, ErrTargetRetired) {
			t.Fatalf("%s: %v", name, e)
		}
	}
	d := &testDispatcher{validate: func(Trigger) error { return ErrTargetRetired }}
	if _, e := acceptRequest(s, tr, key, `{"id":"retired-1"}`, d); !errors.Is(e, ErrTargetRetired) {
		t.Fatalf("request: %v", e)
	}
	if d.calls != 0 {
		t.Fatal("ran")
	}
	if e := s.DeleteTrigger(ctx, tr.ID, tr.Version); e != nil {
		t.Fatalf("delete: %v", e)
	}
}
