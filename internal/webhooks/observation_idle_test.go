package webhooks

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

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
		must(t, s.Observe(ctx, "target", readings, true))
		must(t, s.WatchApps(ctx, Resource{ID: "target"}, []AppSample{{Stack: Resource{ID: "stack1"}, Running: []string{"web"}}}))
		for _, step := range []func(context.Context) error{s.prune, s.ReconcileMetadata, s.reconcileOperations} {
			must(t, step(ctx))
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
	ctx := context.Background()
	s := testService(t, 10)
	now := clock(s, time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	v, base := "running", Event{Type: "container.state_changed", Target: Resource{ID: "target"}}
	for range 2 * int(s.cfg.Retention/time.Hour) {
		must(t, s.observeOne(ctx, "key", base, Observation{"reported", &v}))
		must(t, s.prune(ctx))
		*now = now.Add(time.Hour)
	}
	var n int
	if s.db.QueryRow("SELECT COUNT(*) FROM observations").Scan(&n) != nil || n != 1 {
		t.Fatal("an unchanged reading was forgotten")
	}
}
