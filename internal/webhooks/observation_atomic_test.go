package webhooks

import (
	"context"
	"encoding/json"
	"testing"
)

func TestObservationJournalFailureCannotAdvanceBaseline(t *testing.T) {
	ctx := context.Background()
	s := testService(t, 10)
	a, b := "running", "exited"
	base := Event{Type: "container.state_changed", Target: Resource{ID: "target"}}
	must(t, s.observeOne(ctx, "key", base, Observation{Availability: "reported", Value: &a}))
	if _, e := s.db.ExecContext(ctx, `CREATE TRIGGER fail_observation BEFORE INSERT ON metadata_mutations WHEN NEW.kind='observation' BEGIN SELECT RAISE(ABORT,'synthetic fault');END`); e != nil {
		t.Fatal(e)
	}
	if e := s.observeOne(ctx, "key", base, Observation{Availability: "reported", Value: &b}); e == nil {
		t.Fatal("journal failure hidden")
	}
	var payload []byte
	s.db.QueryRowContext(ctx, "SELECT value FROM observations WHERE id='key'").Scan(&payload)
	var v Observation
	if json.Unmarshal(payload, &v) != nil || v.Value == nil || *v.Value != "running" {
		t.Fatal("baseline advanced without durable event intent")
	}
}
func TestObservationSurvivesFullDeliveryQueue(t *testing.T) {
	ctx := context.Background()
	s := testService(t, 1)
	ep := subscribe(t, s, "container.state_changed", "operation.completed")
	must(t, s.Publish(ctx, testEvent("fill")))
	a, b := "running", "exited"
	base := Event{Type: "container.state_changed", Target: Resource{ID: "target"}}
	s.observeOne(ctx, "key", base, Observation{Availability: "reported", Value: &a})
	must(t, s.observeOne(ctx, "key", base, Observation{Availability: "reported", Value: &b}))
	must(t, s.ReconcileMetadata(ctx))
	s.db.ExecContext(ctx, "UPDATE deliveries SET status='delivered'")
	must(t, s.deliverWaiting(ctx))
	ds, _ := s.Deliveries(ctx, ep.ID)
	if len(ds) != 2 {
		t.Fatal("durable transition not retried after delivery capacity", len(ds))
	}
}
