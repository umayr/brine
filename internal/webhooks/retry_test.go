package webhooks

import (
	"context"
	"testing"
	"time"
)

// await fails the test when done is not true in time.
func await(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for !done() {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for " + what)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// refuseWrites makes every write fail, as a full disk does, until allowed again.
func refuseWrites(t *testing.T, s *Service, refuse bool) {
	t.Helper()
	q := "PRAGMA query_only=OFF"
	if refuse {
		q = "PRAGMA query_only=ON"
	}
	if _, e := s.db.Exec(q); e != nil {
		t.Fatal(e)
	}
}

func TestTriggerWorkerOutlivesStorageErrors(t *testing.T) {
	s := testService(t, 10)
	s.incoming.pause, s.delivery.pause = time.Millisecond, time.Millisecond
	tr, key := testTrigger(t, s)
	d := &testDispatcher{}
	r, e := acceptRequest(s, tr, key, `{"id":"full-disk"}`, d)
	if e != nil {
		t.Fatal(e)
	}
	refuseWrites(t, s, true)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- s.RunTriggers(ctx, d) }()
	defer func() {
		cancel()
		if e := <-stopped; e != nil {
			t.Error(e)
		}
	}()
	await(t, "the failing state", func() bool { return s.Health().Incoming == "failing" })
	refuseWrites(t, s, false)
	await(t, "the request to run", func() bool {
		rows, e := s.Requests(context.Background(), tr.ID)
		return e == nil && len(rows) == 1 && rows[0].ID == r.ID && rows[0].Status == "completed"
	})
	await(t, "the running state", func() bool { return s.Health().Incoming == "running" })
}

func TestResultIsSavedOnceStorageReturns(t *testing.T) {
	s := testService(t, 10)
	s.incoming.pause, s.delivery.pause = time.Millisecond, time.Millisecond
	tr, key := testTrigger(t, s)
	d := &testDispatcher{execute: func(Trigger, IncomingRequest) TriggerResult {
		refuseWrites(t, s, true)
		return TriggerResult{Status: "completed", Outcome: "success"}
	}}
	if _, e := acceptRequest(s, tr, key, `{"id":"fails-after-run"}`, d); e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() { _, e := s.executeOne(context.Background(), d); done <- e }()
	await(t, "the failing save", func() bool { return s.incoming.failing.Load() > 0 })
	refuseWrites(t, s, false)
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	rows, e := s.Requests(context.Background(), tr.ID)
	if e != nil || len(rows) != 1 || rows[0].Status != "completed" || rows[0].Outcome != "success" || d.calls != 1 {
		t.Fatal(rows, e, d.calls)
	}
}

func TestDeliveryWorkerOutlivesStorageErrors(t *testing.T) {
	s := testService(t, 10)
	s.incoming.pause, s.delivery.pause = time.Millisecond, time.Millisecond
	testEndpoint(t, s)
	s.sink = sinkFunc(func(context.Context, sinkRequest) sinkResult { return sinkResult{status: 204} })
	if e := s.Publish(context.Background(), testEvent("evt_full_disk")); e != nil {
		t.Fatal(e)
	}
	refuseWrites(t, s, true)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- s.Run(ctx) }()
	defer func() {
		cancel()
		if e := <-stopped; e != nil {
			t.Error(e)
		}
	}()
	await(t, "the failing state", func() bool { return s.Health().Delivery == "failing" })
	refuseWrites(t, s, false)
	await(t, "the delivery", func() bool {
		all, e := s.Deliveries(context.Background(), "")
		return e == nil && len(all) == 1 && all[0].Status == "delivered"
	})
}

// Whether the receiver took it is not known: the attempt stays unconfirmed, and
// counts, and the next one is not at once.
func TestResultOfADeliveryThatCannotBeSaved(t *testing.T) {
	ctx, s := context.Background(), testService(t, 10)
	ep, _ := testEndpoint(t, s)
	s.sink = sinkFunc(func(context.Context, sinkRequest) sinkResult {
		refuseWrites(t, s, true)
		return sinkResult{status: 204}
	})
	publish(t, s, testEvent("evt_unsaved"))
	if sent, e := s.sendOne(ctx); !sent || e == nil {
		t.Fatal(sent, e)
	}
	refuseWrites(t, s, false)
	if e := s.recoverClaims(ctx); e != nil {
		t.Fatal(e)
	}
	ds, e := s.Deliveries(ctx, ep.ID)
	if e != nil || len(ds) != 1 || ds[0].Status != "pending" || ds[0].Attempts != 1 || ds[0].ErrorCategory != "delivery_unconfirmed" {
		t.Fatalf("%+v %v", ds, e)
	}
	tried, e := s.Attempts(ctx, ds[0].ID)
	if e != nil || len(tried) != 1 || tried[0].HTTPStatus != 0 || tried[0].ErrorCategory != "delivery_unconfirmed" {
		t.Fatalf("%+v %v", tried, e)
	}
}
