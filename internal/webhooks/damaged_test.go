package webhooks

import (
	"context"
	"testing"
	"time"
)

// One record that does not read must not stop the queue.
func TestDamagedRecordIsSetAside(t *testing.T) {
	for _, column := range []string{"record", "binding"} {
		t.Run(column, func(t *testing.T) {
			ctx := context.Background()
			s := testService(t, 10)
			now := time.Date(2030, 1, 1, 2, 0, 0, 0, time.UTC)
			s.now = func() time.Time { return now }
			a, b := dailyTrigger(t, s, "a", "03:00"), dailyTrigger(t, s, "b", "03:00")
			now = time.Date(2030, 1, 1, 3, 0, 0, 0, time.UTC)
			if e := s.with(nil).queueSchedules(ctx, now); e != nil {
				t.Fatal(e)
			}
			if _, e := s.db.Exec("UPDATE incoming_requests SET "+column+"=CAST('{cut' AS BLOB),created=created-1 WHERE trigger_id=?", a.ID); e != nil {
				t.Fatal(e)
			}
			started, release := make(chan string, 2), make(chan struct{})
			close(release)
			run, stop := context.WithCancel(ctx)
			done := make(chan error)
			go func() { done <- s.RunTriggers(run, blockingDispatcher{started: started, release: release}) }()
			defer func() { stop(); <-done }()
			select {
			case <-started:
			case <-time.After(10 * time.Second):
				t.Fatal("the other stack's request never ran")
			}
			if n, e := s.DamagedRequests(ctx); n != 1 || e != nil {
				t.Fatal(n, e)
			}
			// The damaged one is gone; its schedule's run, which never started,
			// may be queued again.
			rows, e := s.Requests(ctx, b.ID)
			if e != nil || len(rows) != 1 {
				t.Fatal(rows, e)
			}
		})
	}
}

// One that may have run goes on holding its stack.
func TestDamagedRunningRecordStaysUnknown(t *testing.T) {
	for _, column := range []string{"record", "binding"} {
		t.Run(column, func(t *testing.T) {
			ctx := context.Background()
			s := testService(t, 10)
			now := time.Date(2030, 1, 1, 2, 0, 0, 0, time.UTC)
			s.now = func() time.Time { return now }
			a := dailyTrigger(t, s, "a", "03:00")
			now = time.Date(2030, 1, 1, 3, 0, 0, 0, time.UTC)
			if e := s.with(nil).queueSchedules(ctx, now); e != nil {
				t.Fatal(e)
			}
			if _, e := s.db.Exec("UPDATE incoming_requests SET status='running'," + column + "=CAST('{cut' AS BLOB)"); e != nil {
				t.Fatal(e)
			}
			if e := s.setAsideDamaged(ctx); e != nil {
				t.Fatal(e)
			}
			rows, _, e := s.UnresolvedRequests(ctx, "")
			if e != nil || len(rows) != 1 || rows[0].Status != "unknown" || rows[0].Reason != ReasonUnreadable || rows[0].Binding.StackID != a.StackID {
				t.Fatalf("%+v %v", rows, e)
			}
		})
	}
}
