package webhooks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestSignedDeliveryAndAttemptHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	ep, key := testEndpoint(t, s)
	s.Publish(ctx, testEvent("evt_signed"))
	called := false
	s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		called = true
		body, _ := io.ReadAll(r.Body)
		if r.URL.String() != ep.URL || r.Header.Get("Brine-Event-ID") != "evt_signed" || r.Header.Get("Brine-Delivery-ID") == "" {
			t.Error("delivery identity missing")
		}
		if e := Verify([]byte(key), r.Header.Get("Brine-Timestamp"), r.Header.Get("Brine-Signature"), body, s.now()); e != nil {
			t.Error(e)
		}
		return &http.Response{StatusCode: 204, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("sensitive response not retained"))}, nil
	})}
	if sent, e := s.sendOne(ctx); !sent || e != nil {
		t.Fatalf("send %v %v", sent, e)
	}
	if !called {
		t.Fatal("not delivered")
	}
	ds, _ := s.Deliveries(ctx, ep.ID)
	if ds[0].Status != "delivered" || ds[0].Event.Outcome != "unknown" {
		t.Fatal("delivery altered operation outcome")
	}
	as, e := s.Attempts(ctx, ds[0].ID)
	if e != nil || len(as) != 1 || as[0].HTTPStatus != 204 {
		t.Fatal("attempt not recorded")
	}
	testutil.OK(t, s.Redeliver(ctx, ds[0].ID))
	s.sendOne(ctx)
	ds, _ = s.Deliveries(ctx, ep.ID)
	if ds[0].Attempts != 2 {
		t.Fatal("redelivery history lost")
	}
}
func TestRetryPolicyAndPause(t *testing.T) {
	t.Parallel()
	for _, status := range []int{200, 302, 400, 401, 408, 429, 500, 503} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			ctx := context.Background()
			s := testService(t, 10)
			ep, _ := testEndpoint(t, s)
			s.Publish(ctx, testEvent("evt_retry"))
			s.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: status, Header: http.Header{"Retry-After": []string{"3600"}}, Body: io.NopCloser(strings.NewReader("private"))}, nil
			})}
			s.sendOne(ctx)
			ds, _ := s.Deliveries(ctx, ep.ID)
			want := DeliveryExhausted
			if status == 200 {
				want = "delivered"
			} else if status == 408 || status == 429 || status >= 500 {
				want = "pending"
			}
			if ds[0].Status != want {
				t.Fatalf("%d: %s", status, ds[0].Status)
			}
			if want == "pending" && ds[0].NextAttemptAt.Sub(ds[0].UpdatedAt) < 59*time.Minute {
				t.Fatal("Retry-After ignored")
			}
		})
	}
	ctx := context.Background()
	s := testService(t, 10)
	ep, _ := testEndpoint(t, s)
	s.Publish(ctx, testEvent("evt_paused"))
	ep.Enabled = false
	s.SaveEndpoint(ctx, ep)
	if sent, e := s.sendOne(ctx); sent || e != nil {
		t.Fatal("paused endpoint sent")
	}
}
func TestNetworkErrorsAreSanitizedAndBounded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	ep, _ := testEndpoint(t, s)
	s.Publish(ctx, testEvent("evt_network"))
	s.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("credential=private") })}
	for attempt := 1; attempt <= 8; attempt++ {
		s.db.Exec("UPDATE deliveries SET next_at=0")
		sent, e := s.sendOne(ctx)
		if !sent || e != nil {
			t.Fatal(e)
		}
	}
	ds, _ := s.Deliveries(ctx, ep.ID)
	if ds[0].Status != "exhausted" || ds[0].Attempts != 8 || ds[0].ErrorCategory != "network_unavailable" {
		t.Fatalf("unbounded or raw error: %+v", ds[0])
	}
}
func TestRunCloseDrain(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	done := make(chan error, 1)
	go func() { done <- s.Run(context.Background()) }()
	testutil.Eventually(t, "the worker", func() bool { return s.Health().Delivery == "running" })
	testutil.OK(t, s.Close())
	select {
	case e := <-done:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(time.Second):
		t.Fatal("worker did not drain")
	}
	if e := s.Run(context.Background()); !errors.Is(e, ErrConflict) {
		t.Fatal("closed service restarted")
	}
}
func TestRetryAfterBounds(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, raw := range []string{"-1", "invalid", "9223372036854775808"} {
		if parseRetryAfter(raw, now) != 0 {
			t.Errorf("accepted %s", raw)
		}
	}
	if parseRetryAfter("999999999", now) != time.Hour {
		t.Fatal("unbounded retry-after")
	}
}

// sendOne is startDelivery and then the wait for what it started.
func (s *Service) sendOne(ctx context.Context) (bool, error) {
	started, e := s.startDelivery(ctx)
	s.sends.Wait()
	if s.stranded.Load() {
		e = errStorage
	}
	return started, e
}

// A receiver that never answers holds up neither the other endpoint nor the
// alerts, and is itself asked once at a time.
func TestDeadEndpointDelaysNoOther(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(context.Background())
	s, f, now := alertService(t)
	dead, _ := testEndpoint(t, s)
	alive, _, e := s.SaveEndpoint(ctx, Endpoint{Name: "Alive", URL: "https://alive.example.com/a", Events: []string{"operation.completed"}, Enabled: true})
	if e != nil {
		t.Fatal(e)
	}
	addDestination(t, s, AlertInput{Name: "Phone", Kind: AlertNtfy, Address: "https://ntfy.example.com/a"})
	const events = 3
	for i := range events {
		publish(t, s, deployEvent(fmt.Sprint("evt_", i), "failure", ""))
	}
	*now = now.Add(alertWindow)
	var asked atomic.Int32
	s.sink = sinkFunc(func(ctx context.Context, r sinkRequest) sinkResult {
		if r.url == dead.URL {
			asked.Add(1)
			<-ctx.Done()
			return sinkResult{category: "network_unavailable", retry: true}
		}
		return sinkResult{status: 204}
	})
	ran := make(chan error)
	go func() { ran <- s.Run(ctx) }()
	defer func() {
		stop()
		if e := <-ran; e != nil {
			t.Error(e)
		}
		if len(f.got) != 1 {
			t.Errorf("alerts: %+v", f.got)
		}
	}()
	testutil.Eventually(t, "the deliveries beside a dead endpoint", func() bool {
		ds, e := s.Deliveries(ctx, alive.ID)
		testutil.OK(t, e)
		delivered := 0
		for _, d := range ds {
			if d.Status == "delivered" {
				delivered++
			}
		}
		return delivered == events
	})
	testutil.Eventually(t, "the dead endpoint to be asked", func() bool { return asked.Load() > 0 })
	testutil.Eventually(t, "the alert", func() bool {
		all, e := s.AlertDestinations(ctx)
		testutil.OK(t, e)
		return all[0].Waiting == 0
	})
	if n := asked.Load(); n != 1 {
		t.Fatalf("the dead endpoint was asked %d times at once", n)
	}
}

func TestExpiredBacklogReportsProgressBeforeLiveDelivery(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	ctx := context.Background()
	testEndpoint(t, s)
	for _, id := range []string{"evt_old_a", "evt_old_b", "evt_old_c"} {
		testutil.OK(t, s.Publish(ctx, testEvent(id)))
	}
	clock(s, s.now().Add(25*time.Hour))
	testutil.OK(t, s.Publish(ctx, testEvent("evt_fresh")))
	calls := 0
	s.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 204, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	for i := 0; i < 4; i++ {
		progress, e := s.sendOne(ctx)
		if e != nil || !progress {
			t.Fatal("queue unnecessarily waits despite progress", i, progress, e)
		}
		if i < 3 && calls != 0 {
			t.Fatal("expired delivery sent")
		}
	}
	if calls != 1 {
		t.Fatal("live receiver starved", calls)
	}
	if progress, e := s.sendOne(ctx); e != nil || progress {
		t.Fatal("empty queue", progress, e)
	}
}

func TestStoppedIncomingWorkerRefusesNewButPreservesDuplicate(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	tr, key := testTrigger(t, s)
	d := &testDispatcher{}
	first, err := acceptRequest(s, tr, key, `{"id":"accepted-before-stop"}`, d)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	testutil.OK(t, s.RunTriggers(ctx, d))
	duplicate, err := acceptRequest(s, tr, key, `{"id":"accepted-before-stop"}`, nil)
	if err != nil || duplicate.ID != first.ID {
		t.Fatal("stopped worker lost duplicate read", err)
	}
	if _, err = acceptRequest(s, tr, key, `{"id":"new-after-stop"}`, d); err != errStorage {
		t.Fatal("stopped worker accepted new work", err)
	}
}
func TestRetryDeadlineAtClaimStillAllowsExplicitRedelivery(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	ctx := context.Background()
	ep, _ := testEndpoint(t, s)
	testutil.OK(t, s.Publish(ctx, testEvent("evt_offline_deadline")))
	clock(s, s.now().Add(25*time.Hour))
	calls := 0
	s.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 204, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	if _, err := s.sendOne(ctx); err != nil {
		t.Fatal(err)
	}
	ds, err := s.Deliveries(ctx, ep.ID)
	if err != nil || len(ds) != 1 || ds[0].Status != "exhausted" || ds[0].Attempts != 0 || calls != 0 {
		t.Fatal("late automatic request sent", ds, err, calls)
	}
	testutil.OK(t, s.Redeliver(ctx, ds[0].ID))
	if sent, err := s.sendOne(ctx); err != nil || !sent || calls != 1 {
		t.Fatal("explicit redelivery refused", sent, err, calls)
	}
}

func TestInFlightRevocationCannotResurrectRetry(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"url", "secret", "delete"} {
		t.Run(change, func(t *testing.T) {
			ctx := context.Background()
			s := testService(t, 10)
			ep, originalKey := testEndpoint(t, s)
			s.Publish(ctx, testEvent("evt_revoke"))
			s.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				switch change {
				case "url":
					ep.URL = "https://replacement.example.com/events"
					_, key, e := s.SaveEndpoint(ctx, ep)
					if e != nil || key == "" || key == originalKey {
						t.Error("URL transfer did not rotate key")
					}
				case "secret":
					if _, e := s.RotateSecret(ctx, ep.ID, ep.Version); e != nil {
						t.Error(e)
					}
				case "delete":
					if e := s.DeleteEndpoint(ctx, ep.ID, ep.Version); e != nil {
						t.Error(e)
					}
				}
				return &http.Response{StatusCode: 503, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
			})}
			if _, e := s.sendOne(ctx); e != nil {
				t.Fatal(e)
			}
			ds, _ := s.Deliveries(ctx, ep.ID)
			if ds[0].Status != "cancelled" {
				t.Fatalf("retired delivery resurrected: %+v", ds[0])
			}
			if sent, e := s.sendOne(ctx); sent || e != nil {
				t.Fatal("retired request retried")
			}
		})
	}
}
func TestScopeUsesStableIDOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	ep, _ := testEndpoint(t, s)
	ep.Stacks = []string{"subscribed-id"}
	s.SaveEndpoint(ctx, ep)
	event := testEvent("evt_collision")
	event.Stack.ID = "other-id"
	event.Stack.Name = "subscribed-id"
	testutil.OK(t, s.Publish(ctx, event))
	ds, _ := s.Deliveries(ctx, ep.ID)
	if len(ds) != 0 {
		t.Fatal("name collision escaped scope")
	}
}
func TestCrashReservationsBoundRetries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	ep, _ := testEndpoint(t, s)
	s.Publish(ctx, testEvent("evt_crash"))
	for n := 1; n <= 8; n++ {
		s.db.Exec("UPDATE deliveries SET next_at=0")
		c, e := s.claim(ctx)
		if e != nil || c.Attempts != n {
			t.Fatalf("reservation %d: %+v %v", n, c, e)
		}
		testutil.OK(t, s.recoverClaims(ctx))
	}
	ds, _ := s.Deliveries(ctx, ep.ID)
	if ds[0].Status != "exhausted" || ds[0].Attempts != 8 {
		t.Fatal("crashes escaped budget")
	}
	as, _ := s.Attempts(ctx, ds[0].ID)
	if len(as) != 8 {
		t.Fatal("abandoned attempts not recorded")
	}
}
func TestMissingVerifierFailsClosed(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	testEndpoint(t, s)
	s.db.Exec("DELETE FROM metadata WHERE key='key-check'")
	cfg := s.cfg
	cfg.EncryptionKey = make([]byte, 32)
	s.Close()
	if reopened, e := Open(cfg); e == nil {
		reopened.Close()
		t.Fatal("populated store accepted missing verifier")
	}
}
func TestWorkerCanRestartAfterCancellation(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if e := s.Run(ctx); e != nil && !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	if e := s.Run(ctx); e != nil && !errors.Is(e, context.Canceled) {
		t.Fatal("worker cannot restart", e)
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
	t.Parallel()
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
	testutil.Eventually(t, "the failing state", func() bool { return s.Health().Incoming == "failing" })
	refuseWrites(t, s, false)
	testutil.Eventually(t, "the request to run", func() bool {
		rows, e := s.Requests(context.Background(), tr.ID)
		return e == nil && len(rows) == 1 && rows[0].ID == r.ID && rows[0].Status == "completed"
	})
	testutil.Eventually(t, "the running state", func() bool { return s.Health().Incoming == "running" })
}

func TestResultIsSavedOnceStorageReturns(t *testing.T) {
	t.Parallel()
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
	testutil.Eventually(t, "the failing save", func() bool { return s.incoming.failing.Load() > 0 })
	refuseWrites(t, s, false)
	testutil.OK(t, <-done)
	rows, e := s.Requests(context.Background(), tr.ID)
	if e != nil || len(rows) != 1 || rows[0].Status != "completed" || rows[0].Outcome != "success" || d.calls != 1 {
		t.Fatal(rows, e, d.calls)
	}
}

func TestDeliveryWorkerOutlivesStorageErrors(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	s.incoming.pause, s.delivery.pause = time.Millisecond, time.Millisecond
	testEndpoint(t, s)
	s.sink = sinkFunc(func(context.Context, sinkRequest) sinkResult { return sinkResult{status: 204} })
	testutil.OK(t, s.Publish(context.Background(), testEvent("evt_full_disk")))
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
	testutil.Eventually(t, "the failing state", func() bool { return s.Health().Delivery == "failing" })
	refuseWrites(t, s, false)
	testutil.Eventually(t, "the delivery", func() bool {
		all, e := s.Deliveries(context.Background(), "")
		return e == nil && len(all) == 1 && all[0].Status == "delivered"
	})
}

// Whether the receiver took it is not known: the attempt stays unconfirmed, and
// counts, and the next one is not at once.
func TestResultOfADeliveryThatCannotBeSaved(t *testing.T) {
	t.Parallel()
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
	testutil.OK(t, s.recoverClaims(ctx))
	ds, e := s.Deliveries(ctx, ep.ID)
	if e != nil || len(ds) != 1 || ds[0].Status != "pending" || ds[0].Attempts != 1 || ds[0].ErrorCategory != "delivery_unconfirmed" {
		t.Fatalf("%+v %v", ds, e)
	}
	tried, e := s.Attempts(ctx, ds[0].ID)
	if e != nil || len(tried) != 1 || tried[0].HTTPStatus != 0 || tried[0].ErrorCategory != "delivery_unconfirmed" {
		t.Fatalf("%+v %v", tried, e)
	}
}
