package metricshistory

import (
	"context"
	"slices"
	"testing"
	"time"
)

const (
	hostA = "aa00aa00aa00aa00"
	hostB = "bb00bb00bb00bb00"
	gone  = "cc00cc00cc00cc00" // no longer paired; its rows stay in the file
)

// seedClear records old and new samples for three hosts and returns the cutoff
// between them.
func seedClear(t *testing.T, s *Store, now time.Time) time.Time {
	t.Helper()
	cutoff := now.Add(-30 * 24 * time.Hour)
	for _, host := range []string{hostA, hostB, gone} {
		for i := range 3 {
			s.Record(host, sample(cutoff.Add(-time.Duration(i+1)*time.Hour), 0.1))
		}
		for i := range 2 {
			s.Record(host, sample(now.Add(-time.Duration(i+1)*time.Hour), 0.2))
		}
	}
	return cutoff
}

func TestClearDeletesOnlyTheChosenRows(t *testing.T) {
	t.Parallel()
	s, _ := openTest(t, 0)
	now := time.Now().UTC().Truncate(time.Second)
	cutoff := seedClear(t, s, now)
	ctx := context.Background()

	hosts, err := s.Hosts(ctx)
	if err != nil || !slices.Equal(hosts, []string{hostA, hostB, gone}) {
		t.Fatalf("hosts %v %v", hosts, err)
	}

	// One host: its three old rows go; its new rows and the other hosts' stay.
	preview, err := s.Preview(ctx, hostA, cutoff)
	if err != nil || preview.Samples != 3 {
		t.Fatalf("preview %+v %v", preview, err)
	}
	if preview.From.After(preview.To) || preview.To.After(cutoff) {
		t.Fatalf("preview range %v to %v", preview.From, preview.To)
	}
	n, err := s.Clear(ctx, hostA, cutoff)
	if err != nil || n != preview.Samples {
		t.Fatalf("cleared %d, previewed %d: %v", n, preview.Samples, err)
	}
	if again, _ := s.Preview(ctx, hostA, cutoff); again.Samples != 0 || !again.From.IsZero() {
		t.Fatalf("after clearing: %+v", again)
	}
	if p, _ := s.Preview(ctx, hostB, cutoff); p.Samples != 3 {
		t.Fatalf("another host lost rows: %d", p.Samples)
	}

	// Every host: the rest of the old rows go, and nothing newer than the cutoff.
	n, err = s.Clear(ctx, "", cutoff)
	if err != nil || n != 6 {
		t.Fatalf("all hosts cleared %d: %v", n, err)
	}
	read, err := s.Read(ctx, hostA, now.Add(-3*time.Hour), now, time.Hour)
	if err != nil || read[len(read)-1].CPU == nil {
		t.Fatalf("new rows of a cleared host: %v %+v", err, read)
	}
	if p, _ := s.Preview(ctx, "", now.Add(time.Hour)); p.Samples != 6 {
		t.Fatalf("new rows left: %d, want 2 per host", p.Samples)
	}
}

// A clear larger than one batch deletes every row in it and no more.
func TestClearWorksInBatches(t *testing.T) {
	t.Parallel()
	s, _ := openTest(t, 0)
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	const total = clearBatch*2 + 17
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := range total {
		if _, err := tx.Exec(`INSERT INTO samples (host, at, cpu) VALUES (?, ?, 0.5)`, hostA, from.Add(time.Duration(i)*time.Second).Unix()); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	cutoff := from.Add(total * time.Second)
	n, err := s.Clear(context.Background(), hostA, cutoff)
	if err != nil || n != total {
		t.Fatalf("cleared %d of %d: %v", n, total, err)
	}
	if p, _ := s.Preview(context.Background(), "", cutoff.Add(time.Hour)); p.Samples != 0 {
		t.Fatalf("%d rows left", p.Samples)
	}
}

// Recording goes on after a clear, for the host that was cleared too.
func TestRecordingContinuesAfterAClear(t *testing.T) {
	t.Parallel()
	s, _ := openTest(t, 0)
	now := time.Now().UTC().Truncate(time.Second)
	cutoff := seedClear(t, s, now)
	if _, err := s.Clear(context.Background(), "", cutoff); err != nil {
		t.Fatal(err)
	}
	s.Record(hostA, sample(now, 0.9))
	if !s.Status().Recording {
		t.Fatalf("recording stopped: %s", s.Status().Reason)
	}
	p, err := s.Preview(context.Background(), hostA, now.Add(time.Hour))
	if err != nil || p.Samples != 3 {
		t.Fatalf("host A after a record: %+v %v", p, err)
	}
}

// A failed clear says so and reports what it deleted before the failure.
func TestClearFailureIsReported(t *testing.T) {
	t.Parallel()
	s, _ := openTest(t, 0)
	now := time.Now().UTC().Truncate(time.Second)
	cutoff := seedClear(t, s, now)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Clear(ctx, "", cutoff); err == nil {
		t.Fatal("a cancelled clear reported success")
	}
	if _, err := s.Preview(ctx, "", cutoff); err == nil {
		t.Fatal("a cancelled preview reported success")
	}

	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Clear(context.Background(), "", cutoff); err == nil || n != 0 {
		t.Fatalf("a closed history cleared %d: %v", n, err)
	}
	if _, err := (Failed{Reason: "off"}).Clear(context.Background(), "", cutoff); err == nil {
		t.Fatal("a failed history cleared")
	}
}
