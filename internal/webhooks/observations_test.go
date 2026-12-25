package webhooks

import (
	"context"
	"testing"
)

func TestObservationBaselineAndDurableTransitions(t *testing.T) {
	ctx := context.Background()
	s := testService(t, 10)
	ep := subscribe(t, s, "container.state_changed")
	base := Event{Type: "container.state_changed", Target: Resource{ID: "target"}, Container: &Resource{ID: "container"}}
	running := "running"
	exited := "exited"
	for _, v := range []Observation{{Availability: "reported", Value: &running}, {Availability: "reported", Value: &running}, {Availability: "reported", Value: &exited}, {Availability: "unavailable"}} {
		must(t, s.observeOne(ctx, "container-state", base, v))
	}
	for i := 0; i < 2; i++ {
		must(t, s.ReconcileMetadata(ctx))
	}
	ds, _ := s.Deliveries(ctx, ep.ID)
	if len(ds) != 2 {
		t.Fatal("baseline, replay or lost transition", len(ds))
	}
	for _, d := range ds {
		if d.Event.Observation == nil || d.Event.Outcome != "" || d.Event.Effects != "" {
			t.Fatal("observation invented execution outcome")
		}
	}
}
func TestMissingObservationsInvalidateOnceWithoutInventingRemoval(t *testing.T) {
	ctx := context.Background()
	s := testService(t, 10)
	v := "running"
	base := Event{Type: "container.state_changed", Target: Resource{ID: "target"}, Container: &Resource{ID: "container"}}
	s.observeOne(ctx, "state", base, Observation{Availability: "reported", Value: &v})
	for i := 0; i < 2; i++ {
		must(t, s.Observe(ctx, "target", nil, true))
	}
	var n int
	s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM metadata_mutations WHERE kind='observation'").Scan(&n)
	if n != 1 {
		t.Fatal("missing readings replayed or invented removal", n)
	}
}
func TestSamplingJoinedByClose(t *testing.T) {
	s := testService(t, 10)
	started := make(chan struct{})
	ended := make(chan struct{})
	s.sampler.sample = func(ctx context.Context) error { close(started); <-ctx.Done(); close(ended); return ctx.Err() }
	done := make(chan error, 1)
	go func() { done <- s.Run(context.Background()) }()
	<-started
	must(t, s.Close())
	<-ended
	must(t, <-done)
}
