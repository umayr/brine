package webhooks

import (
	"context"
	"testing"
	"time"
)

func TestRetiredObservationExpiresWithoutLosingCommittedEvent(t *testing.T) {
	ctx := context.Background()
	s := testService(t, 10)
	now := clock(s, s.now())
	v := "running"
	base := Event{Type: "container.state_changed", Target: Resource{ID: "target"}}
	must(t, s.observeOne(ctx, "retired", base, Observation{Availability: "reported", Value: &v}))
	must(t, s.Observe(ctx, "target", nil, true))
	*now = now.Add(s.cfg.Retention + time.Hour)
	must(t, s.Observe(ctx, "target", nil, true))
	must(t, s.prune(ctx))
	var states, intents int
	s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM observations").Scan(&states)
	s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM metadata_mutations WHERE kind='observation' AND state='committed'").Scan(&intents)
	if states != 0 || intents != 1 {
		t.Fatal("retired state pinned capacity or committed event lost", states, intents)
	}
}
