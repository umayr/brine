package webhooks

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

func TestObservationBaselineAndDurableTransitions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	ep := subscribe(t, s, "container.state_changed")
	base := Event{Type: "container.state_changed", Target: Resource{ID: "target"}, Container: &Resource{ID: "container"}}
	running := "running"
	exited := "exited"
	for _, v := range []Observation{{Availability: "reported", Value: &running}, {Availability: "reported", Value: &running}, {Availability: "reported", Value: &exited}, {Availability: "unavailable"}} {
		testutil.OK(t, s.observeOne(ctx, "container-state", base, v))
	}
	for i := 0; i < 2; i++ {
		testutil.OK(t, s.ReconcileMetadata(ctx))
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
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	v := "running"
	base := Event{Type: "container.state_changed", Target: Resource{ID: "target"}, Container: &Resource{ID: "container"}}
	s.observeOne(ctx, "state", base, Observation{Availability: "reported", Value: &v})
	for i := 0; i < 2; i++ {
		testutil.OK(t, s.Observe(ctx, "target", nil, true))
	}
	var n int
	s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM metadata_mutations WHERE kind='observation'").Scan(&n)
	if n != 1 {
		t.Fatal("missing readings replayed or invented removal", n)
	}
}
func TestSamplingJoinedByClose(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	started := make(chan struct{})
	ended := make(chan struct{})
	s.sampler.sample = func(ctx context.Context) error { close(started); <-ctx.Done(); close(ended); return ctx.Err() }
	done := make(chan error, 1)
	go func() { done <- s.Run(context.Background()) }()
	<-started
	testutil.OK(t, s.Close())
	<-ended
	testutil.OK(t, <-done)
}

// observeOne observes one reading of the event's target.
func (s *Service) observeOne(ctx context.Context, key string, base Event, v Observation) error {
	return s.Observe(ctx, base.Target.ID, []Reading{{key, base, v}}, false)
}

// written is the content of the database's files, which any write changes.
func written(t *testing.T, s *Service) string {
	t.Helper()
	out := ""
	for _, name := range []string{"webhooks.db", "webhooks.db-wal"} {
		b, e := os.ReadFile(filepath.Join(s.cfg.Directory, name))
		if e != nil {
			t.Fatal(e)
		}
		out += fmt.Sprintf("%x ", sha256.Sum256(b))
	}
	return out
}

// What the workers do each second and minute writes nothing while no container
// changes and nothing is due, whatever is set up.
func TestIdleRoundsWriteNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	now := clock(s, time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	subscribe(t, s, "container.state_changed")
	if _, e := s.SaveAlertDestination(ctx, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example.com/x", Kinds: []string{"app_broke", "host"}}); e != nil {
		t.Fatal(e)
	}
	for i := range 20 {
		if _, _, e := s.SaveTrigger(ctx, Trigger{Name: "night", StackID: fmt.Sprint("stack", i), TargetID: "target", Action: ActionBackup, Job: "backup", Enabled: true, Schedule: &DailySchedule{At: "03:00", Zone: "UTC"}}); e != nil {
			t.Fatal(e)
		}
	}
	running := "running"
	round := func(changed int) {
		var readings []Reading
		for i := range 60 {
			v := running
			if i < changed {
				v = "exited"
			}
			readings = append(readings, Reading{fmt.Sprint("c", i), Event{Type: "container.state_changed", Target: Resource{ID: "target"}}, Observation{"reported", &v}})
		}
		testutil.OK(t, s.Observe(ctx, "target", readings, true))
		testutil.OK(t, s.WatchApps(ctx, Resource{ID: "target"}, []AppSample{{Stack: Resource{ID: "stack1"}, Running: []string{"web"}}}))
		for _, step := range []func(context.Context) error{s.prune, s.ReconcileMetadata, s.reconcileOperations} {
			testutil.OK(t, step(ctx))
		}
		if _, e := s.sendOne(ctx); e != nil {
			t.Fatal(e)
		}
		if _, e := s.sendDue(ctx); e != nil {
			t.Fatal(e)
		}
		queueDue(t, s)
	}
	round(0)
	before := written(t, s)
	for range 20 {
		*now = now.Add(time.Minute)
		round(0)
	}
	if written(t, s) != before {
		t.Fatal("an idle round wrote to the database")
	}
	round(1)
	if written(t, s) == before {
		t.Fatal("a change was not written")
	}
}

// An unchanged reading outlives the retention, after which it would be taken as
// a first one and a change since then not be told.
func TestUnchangedReadingIsKeptPastTheRetention(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	now := clock(s, time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	v, base := "running", Event{Type: "container.state_changed", Target: Resource{ID: "target"}}
	for range 2 * int(s.cfg.Retention/time.Hour) {
		testutil.OK(t, s.observeOne(ctx, "key", base, Observation{"reported", &v}))
		testutil.OK(t, s.prune(ctx))
		*now = now.Add(time.Hour)
	}
	var n int
	if s.db.QueryRow("SELECT COUNT(*) FROM observations").Scan(&n) != nil || n != 1 {
		t.Fatal("an unchanged reading was forgotten")
	}
}

func TestObservationJournalFailureCannotAdvanceBaseline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	a, b := "running", "exited"
	base := Event{Type: "container.state_changed", Target: Resource{ID: "target"}}
	testutil.OK(t, s.observeOne(ctx, "key", base, Observation{Availability: "reported", Value: &a}))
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
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 1)
	ep := subscribe(t, s, "container.state_changed", "operation.completed")
	testutil.OK(t, s.Publish(ctx, testEvent("fill")))
	a, b := "running", "exited"
	base := Event{Type: "container.state_changed", Target: Resource{ID: "target"}}
	s.observeOne(ctx, "key", base, Observation{Availability: "reported", Value: &a})
	testutil.OK(t, s.observeOne(ctx, "key", base, Observation{Availability: "reported", Value: &b}))
	testutil.OK(t, s.ReconcileMetadata(ctx))
	s.db.ExecContext(ctx, "UPDATE deliveries SET status='delivered'")
	testutil.OK(t, s.deliverWaiting(ctx))
	ds, _ := s.Deliveries(ctx, ep.ID)
	if len(ds) != 2 {
		t.Fatal("durable transition not retried after delivery capacity", len(ds))
	}
}

func TestRetiredObservationExpiresWithoutLosingCommittedEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	now := clock(s, s.now())
	v := "running"
	base := Event{Type: "container.state_changed", Target: Resource{ID: "target"}}
	testutil.OK(t, s.observeOne(ctx, "retired", base, Observation{Availability: "reported", Value: &v}))
	testutil.OK(t, s.Observe(ctx, "target", nil, true))
	*now = now.Add(s.cfg.Retention + time.Hour)
	testutil.OK(t, s.Observe(ctx, "target", nil, true))
	testutil.OK(t, s.prune(ctx))
	var states, intents int
	s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM observations").Scan(&states)
	s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM metadata_mutations WHERE kind='observation' AND state='committed'").Scan(&intents)
	if states != 0 || intents != 1 {
		t.Fatal("retired state pinned capacity or committed event lost", states, intents)
	}
}

func TestCorruptObservationDoesNotBecomeEmptyBaseline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	v := "running"
	base := Event{Type: "container.state_changed", Target: Resource{ID: "target"}}
	testutil.OK(t, s.observeOne(ctx, "key", base, Observation{Availability: "reported", Value: &v}))
	s.db.ExecContext(ctx, "UPDATE observations SET value='{}' WHERE id='key'")
	if e := s.observeOne(ctx, "key", base, Observation{Availability: "unavailable"}); e == nil {
		t.Fatal("invalid prior state silently replaced")
	}
	if e := s.Observe(ctx, "target", nil, true); e == nil {
		t.Fatal("invalid observation treated as empty inventory")
	}
}
