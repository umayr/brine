package webhooks

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

// While webhooks are off, no event leaves and no signed request runs, and alerts
// and schedules go on.
func TestOnlyWebhooksStopWhileOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var on atomic.Bool
	on.Store(true)
	s := openService(t, Config{Directory: filepath.Join(t.TempDir(), "private"), MaxPending: 10, On: on.Load})
	now := clock(s, time.Date(2030, 1, 1, 2, 0, 0, 0, time.UTC))
	got := receive(t, s)
	addDestination(t, s, AlertInput{Name: "Phone", Kind: AlertNtfy, Address: "https://ntfy.example.com/alerts"})
	ep := subscribe(t, s, OperationCompleted, OperationRejected)
	signed, key := testTrigger(t, s)
	daily := dailyTrigger(t, s, "daily", "03:00")
	d := &testDispatcher{}
	_, e := acceptRequest(s, signed, key, `{"id":"before"}`, d)
	testutil.OK(t, e)

	on.Store(false)
	publish(t, s, deployEvent("evt_while_off", "failed", ""))
	if kept, e := s.Deliveries(ctx, ep.ID); e != nil || len(kept) != 0 {
		t.Fatalf("an event was kept for later: %+v %v", kept, e)
	}
	drain(t, s, now)
	if len(got.got) != 1 || got.got[0].host != "ntfy.example.com" {
		t.Fatalf("the alert was not sent alone: %+v", got.got)
	}
	if _, e := s.Test(ctx, ep.ID); !errors.Is(e, ErrOff) {
		t.Fatal("a test was queued:", e)
	}
	if e := s.Redeliver(ctx, "del_any"); !errors.Is(e, ErrOff) {
		t.Fatal("a delivery was queued again:", e)
	}

	*now = time.Date(2030, 1, 1, 2, 30, 0, 0, time.UTC)
	if ran, e := s.executeOne(ctx, d); ran || e != nil {
		t.Fatal("a signed request ran:", ran, e)
	}
	*now = time.Date(2030, 1, 1, 3, 0, 0, 0, time.UTC)
	queueDue(t, s)
	for range 2 {
		_, e := s.executeOne(ctx, d)
		testutil.OK(t, e)
	}
	if ran := newest(t, s, daily.ID); ran.Status != StatusCompleted {
		t.Fatalf("the schedule did not run: %+v", ran)
	}
	if waits := newest(t, s, signed.ID); waits.Status == StatusCompleted || waits.Status == StatusRunning {
		t.Fatalf("the signed request ran: %+v", waits)
	}

	// Nothing of the time in between comes after it.
	on.Store(true)
	testutil.OK(t, s.deliverWaiting(ctx))
	if kept, e := s.Deliveries(ctx, ep.ID); e != nil || len(kept) != 0 {
		t.Fatalf("an event came late: %+v %v", kept, e)
	}
	publish(t, s, deployEvent("evt_after", "failed", ""))
	if kept, e := s.Deliveries(ctx, ep.ID); e != nil || len(kept) != 1 {
		t.Fatalf("no event once on again: %+v %v", kept, e)
	}
}

// A delivery that was waiting when webhooks were turned off is not sent by the
// worker until they are on.
func TestWorkerSendsNoDeliveryWhileOff(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(context.Background())
	var on atomic.Bool
	on.Store(true)
	asked := make(chan struct{}, 1)
	s := openService(t, Config{Directory: filepath.Join(t.TempDir(), "private"), MaxPending: 10, On: func() bool {
		select {
		case asked <- struct{}{}:
		default:
		}
		return on.Load()
	}})
	sent := make(chan struct{}, 1)
	s.sink = sinkFunc(func(context.Context, sinkRequest) sinkResult {
		sent <- struct{}{}
		return sinkResult{status: 204}
	})
	ep, _ := testEndpoint(t, s)
	testutil.OK(t, s.Publish(ctx, testEvent("evt_waits")))
	on.Store(false)
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	// A pass asks twice, and one answer may be from before: the worker went by the
	// place it sends at.
	for range 5 {
		select {
		case <-asked:
		case <-time.After(10 * time.Second):
			t.Fatal("the worker stands still")
		}
	}
	if got, e := s.Deliveries(ctx, ep.ID); e != nil || len(got) != 1 || got[0].Attempts != 0 {
		t.Fatalf("%+v %v", got, e)
	}
	on.Store(true)
	s.Wake()
	select {
	case <-sent:
	case <-time.After(10 * time.Second):
		t.Fatal("not sent once on again")
	}
	stop()
	testutil.OK(t, <-done)
}

type routineStarter struct {
	testDispatcher
	started int
}

func (d *routineStarter) StartRoutine(context.Context, string) (string, error) {
	d.started++
	return "run_1", nil
}

// A run cannot wait as a stack's work does: a request to a routine's address
// while webhooks are off is refused, and nothing of it starts later.
func TestARoutinesAddressStartsNothingWhileOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var on atomic.Bool
	s := openService(t, Config{Directory: filepath.Join(t.TempDir(), "private"), MaxPending: 10, On: on.Load})
	hook, key, e := s.AddRoutineHook(ctx, "rtn_1", "nightly")
	testutil.OK(t, e)
	d := &routineStarter{}
	const body = `{"id":"one"}`
	if _, e := acceptRequest(s, hook, key, body, d); !errors.Is(e, ErrOff) || d.started != 0 {
		t.Fatal("taken while off:", d.started, e)
	}
	if kept, e := s.Requests(ctx, hook.ID); e != nil || len(kept) != 0 {
		t.Fatalf("kept for later: %+v %v", kept, e)
	}
	on.Store(true)
	if ran, e := s.executeOne(ctx, d); ran || e != nil || d.started != 0 {
		t.Fatal("started later:", ran, d.started, e)
	}
	if _, e := acceptRequest(s, hook, key, body, d); e != nil || d.started != 1 {
		t.Fatal("once on:", d.started, e)
	}
}
