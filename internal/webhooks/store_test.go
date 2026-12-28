package webhooks

import (
	"bytes"
	"context"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

func testService(t testing.TB, max int) *Service {
	t.Helper()
	return openService(t, Config{Directory: filepath.Join(t.TempDir(), "private"), MaxPending: max})
}

// openService opens cfg with the tests' key, and does not wait for the disk, since
// no test cuts the power. At the end every request must have
// one status, in its column and in its record.
func openService(t testing.TB, cfg Config) *Service {
	t.Helper()
	cfg.EncryptionKey = bytes.Repeat([]byte{1}, 32)
	s, e := Open(cfg)
	if e != nil {
		t.Fatal(e)
	}
	if _, e := s.db.Exec("PRAGMA synchronous=OFF"); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		var differ int
		if e := s.db.QueryRow("SELECT COUNT(*) FROM incoming_requests WHERE json_valid(CAST(record AS TEXT)) AND json_extract(CAST(record AS TEXT),'$.status')<>status").Scan(&differ); e == nil && differ != 0 {
			t.Errorf("%d requests have another status in their record", differ)
		}
		s.Close()
	})
	return s
}

// clock has s go by the time it returns, which starts at at.
func clock(s *Service, at time.Time) *time.Time {
	s.now = func() time.Time { return at }
	return &at
}

// queueDue queues the schedules that are due.
func queueDue(t testing.TB, s *Service) {
	t.Helper()
	testutil.OK(t, s.with(nil).queueSchedules(context.Background(), s.now()))
}

// subscribe adds an endpoint for these events.
func subscribe(t *testing.T, s *Service, events ...string) Endpoint {
	t.Helper()
	ep, _ := testEndpoint(t, s)
	ep.Events = events
	_, _, err := s.SaveEndpoint(context.Background(), ep)
	testutil.OK(t, err)
	return ep
}

func testEndpoint(t *testing.T, s *Service) (Endpoint, string) {
	t.Helper()
	ep, secret, e := s.SaveEndpoint(context.Background(), Endpoint{Name: "Example", URL: "https://hooks.example.com/events", Events: []string{"operation.completed"}, Enabled: true})
	if e != nil {
		t.Fatal(e)
	}
	return ep, secret
}
func testEvent(id string) Event {
	return Event{ID: id, SchemaVersion: 1, Type: "operation.completed", OccurredAt: time.Date(2026, 11, 26, 16, 0, 0, 0, time.UTC), Stack: Resource{ID: "example", Name: "example", Kind: "stack"}, Source: Resource{Kind: "git"}, Target: Resource{ID: "local", Kind: "local"}, Action: "deploy", Outcome: "unknown"}
}
func TestAtomicPublishAndDedupe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 1)
	ep, _ := testEndpoint(t, s)
	event := testEvent("evt_one")
	testutil.OK(t, s.Publish(ctx, event))
	testutil.OK(t, s.Publish(ctx, event))
	changed := event
	changed.Outcome = "success"
	if e := s.Publish(ctx, changed); !errors.Is(e, ErrConflict) {
		t.Fatalf("collision: %v", e)
	}
	ds, e := s.Deliveries(ctx, ep.ID)
	if e != nil || len(ds) != 1 || ds[0].Event.Outcome != "unknown" {
		t.Fatalf("deliveries=%+v %v", ds, e)
	}
}

// A dead endpoint's queue is full: what comes then waits for room, and is told
// as an alert at once.
func TestFullQueueHoldsNoAlertBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, now := alertService(t)
	s.cfg.MaxPending = 1
	ep, _ := testEndpoint(t, s)
	addDestination(t, s, AlertInput{Name: "Phone", Kind: AlertNtfy, Address: "https://ntfy.example.com/a"})
	publish(t, s, testEvent("evt_fill"))
	publish(t, s, deployEvent("evt_failed", "failure", ""))
	drain(t, s, now)
	if len(f.got) != 1 {
		t.Fatalf("alerts while the queue is full: %+v", f.got)
	}
	delivered := func() int {
		t.Helper()
		testutil.OK(t, s.deliverWaiting(ctx))
		ds, e := s.Deliveries(ctx, ep.ID)
		if e != nil {
			t.Fatal(e)
		}
		return len(ds)
	}
	if n := delivered(); n != 1 {
		t.Fatalf("%d deliveries in a queue of one", n)
	}
	if _, e := s.db.Exec("UPDATE deliveries SET status='delivered'"); e != nil {
		t.Fatal(e)
	}
	if n := delivered(); n != 2 {
		t.Fatalf("%d deliveries after there was room", n)
	}
}

// The oldest goes first, and events of one moment as they were stored, whatever
// their IDs.
func TestWaitingEventsKeepTheirOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 1)
	at := clock(s, time.Now())
	ep, _ := testEndpoint(t, s)
	publish(t, s, testEvent("evt_fill"))
	for _, id := range []string{"evt_z", "evt_m", "evt_a"} {
		publish(t, s, testEvent(id))
	}
	*at = at.Add(-time.Minute)
	publish(t, s, testEvent("evt_older"))
	*at = at.Add(time.Hour)
	var got []string
	for range 4 {
		if _, e := s.db.Exec("UPDATE deliveries SET status='delivered'"); e != nil {
			t.Fatal(e)
		}
		testutil.OK(t, s.deliverWaiting(ctx))
		var id string
		testutil.OK(t, s.db.QueryRow("SELECT event_id FROM deliveries WHERE status='pending' AND endpoint_id=?", ep.ID).Scan(&id))
		got = append(got, id)
	}
	if want := []string{"evt_older", "evt_z", "evt_m", "evt_a"}; !slices.Equal(got, want) {
		t.Errorf("delivered in the order %v, want %v", got, want)
	}
}

func TestEventNobodyReadsIsNotStored(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	testEndpoint(t, s) // takes operation.completed only
	up, down := "running", "exited"
	event := testEvent("evt_state")
	event.Type, event.Observation = "container.state_changed", &ObservationChange{Previous: Observation{Availability: "reported", Value: &up}, Current: Observation{Availability: "reported", Value: &down}}
	publish(t, s, event)
	publish(t, s, testEvent("evt_deploy"))
	var ids string
	if e := s.db.QueryRow("SELECT group_concat(id) FROM events").Scan(&ids); e != nil || ids != "evt_deploy" {
		t.Fatal(ids, e)
	}
}
func TestEndpointScopeAndVersions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	ep, _ := testEndpoint(t, s)
	ep.Stacks = []string{"other"}
	updated, secret, e := s.SaveEndpoint(ctx, ep)
	if e != nil || secret != "" || updated.Version != 2 {
		t.Fatalf("update %v %s", e, secret)
	}
	if _, _, e = s.SaveEndpoint(ctx, ep); !errors.Is(e, ErrConflict) {
		t.Fatalf("stale update %v", e)
	}
	testutil.OK(t, s.Publish(ctx, testEvent("evt_scope")))
	ds, _ := s.Deliveries(ctx, ep.ID)
	if len(ds) != 0 {
		t.Fatal("scope ignored")
	}
	if e = s.DeleteEndpoint(ctx, ep.ID, ep.Version); !errors.Is(e, ErrConflict) {
		t.Fatal("stale deletion accepted")
	}
	testutil.OK(t, s.DeleteEndpoint(ctx, ep.ID, updated.Version))
}
func TestURLChangeAndRotationRetireQueuedPayloads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	ep, key := testEndpoint(t, s)
	if len(key) != 64 {
		t.Fatal("weak signing secret")
	}
	s.Publish(ctx, testEvent("evt_old"))
	ep.URL = "https://replacement.example.com/events"
	ep, _, e := s.SaveEndpoint(ctx, ep)
	if e != nil {
		t.Fatal(e)
	}
	ds, _ := s.Deliveries(ctx, ep.ID)
	if ds[0].Status != "cancelled" {
		t.Fatal("old queue redirected")
	}
	if e = s.Redeliver(ctx, ds[0].ID); !errors.Is(e, ErrConflict) {
		t.Fatal("retired URL redelivered")
	}
	s.Publish(ctx, testEvent("evt_key"))
	rotated, e := s.RotateSecret(ctx, ep.ID, ep.Version)
	if e != nil || rotated == key {
		t.Fatal("key not rotated")
	}
	ds, _ = s.Deliveries(ctx, ep.ID)
	for _, d := range ds {
		if d.Status != "cancelled" {
			t.Fatal("retired credential pending")
		}
	}
}
func TestEncryptedStorageAndRestartRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	ep, key := testEndpoint(t, s)
	s.Publish(ctx, testEvent("evt_recover"))
	var encrypted []byte
	s.db.QueryRow("SELECT secret FROM endpoints WHERE id=?", ep.ID).Scan(&encrypted)
	if bytes.Contains(encrypted, []byte(key)) {
		t.Fatal("secret in plaintext")
	}
	s.db.Exec("UPDATE deliveries SET status='sending'")
	cfg := s.cfg
	cfg.EncryptionKey = bytes.Repeat([]byte{1}, 32)
	if _, e := Open(cfg); e == nil {
		t.Fatal("concurrent process accepted")
	}
	s.Close()
	wrong := cfg
	wrong.EncryptionKey = bytes.Repeat([]byte{2}, 32)
	if _, e := Open(wrong); e == nil {
		t.Fatal("wrong encryption key accepted")
	}
	reopened, e := Open(cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer reopened.Close()
	ds, e := reopened.Deliveries(ctx, ep.ID)
	if e != nil || len(ds) != 1 || ds[0].Status != "pending" {
		t.Fatalf("recovery %+v %v", ds, e)
	}
}
func TestStorageRejectsSymlinksAndPermissions(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"directory-symlink", "db-symlink", "public-dir", "public-db"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "private")
			os.Mkdir(dir, 0700)
			switch kind {
			case "directory-symlink":
				os.Remove(dir)
				os.Symlink(root, dir)
			case "db-symlink":
				os.Symlink(filepath.Join(root, "elsewhere"), filepath.Join(dir, "webhooks.db"))
			case "public-dir":
				os.Chmod(dir, 0755)
			case "public-db":
				os.WriteFile(filepath.Join(dir, "webhooks.db"), nil, 0644)
			}
			if s, e := Open(Config{Directory: dir, EncryptionKey: bytes.Repeat([]byte{1}, 32)}); e == nil {
				s.Close()
				t.Fatal("unsafe path accepted")
			}
		})
	}
}

// database/sql opens another connection when it gives one up.
func TestAnotherConnectionIsSetUpAlike(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	conn, e := s.db.Conn(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	if e = conn.Raw(func(any) error { return driver.ErrBadConn }); !errors.Is(e, driver.ErrBadConn) {
		t.Fatal(e)
	}
	conn.Close()
	for pragma, want := range map[string]string{"foreign_keys": "1", "synchronous": "2", "busy_timeout": "5000", "journal_mode": "wal"} {
		var got string
		if e := s.db.QueryRow("PRAGMA " + pragma).Scan(&got); e != nil || got != want {
			t.Errorf("%s is %q, want %q (%v)", pragma, got, want, e)
		}
	}
}

// Without them each reads all that is kept, for every request or removed event,
// and everything else waits.
func TestCountsAndPruneFindTheirRowsByIndex(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	for _, c := range []struct {
		query, index string
		args         []any
	}{
		{requestsSince, "incoming_recent (trigger_id=? AND created>?)", []any{"trg_a", 0}},
		{pruneEvents, "delivery_event (event_id=?)", []any{0}},
		{oldestWaiting, "SEARCH events USING INDEX sqlite_autoindex_events_1 (id=?)", nil},
	} {
		rows, e := s.db.Query("EXPLAIN QUERY PLAN "+c.query, c.args...)
		if e != nil {
			t.Fatal(e)
		}
		var plan string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			testutil.OK(t, rows.Scan(&id, &parent, &unused, &detail))
			plan += detail + "\n"
		}
		rows.Close()
		if !strings.Contains(plan, c.index) {
			t.Errorf("%s\nis read by\n%s", c.query, plan)
		}
	}
}
