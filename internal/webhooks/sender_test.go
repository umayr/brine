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
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestSignedDeliveryAndAttemptHistory(t *testing.T) {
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
	if e = s.Redeliver(ctx, ds[0].ID); e != nil {
		t.Fatal(e)
	}
	s.sendOne(ctx)
	ds, _ = s.Deliveries(ctx, ep.ID)
	if ds[0].Attempts != 2 {
		t.Fatal("redelivery history lost")
	}
}
func TestRetryPolicyAndPause(t *testing.T) {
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
			want := "exhausted"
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
	s := testService(t, 10)
	done := make(chan error, 1)
	go func() { done <- s.Run(context.Background()) }()
	deadline := time.Now().Add(time.Second)
	for !s.running.Load() {
		if time.Now().After(deadline) {
			t.Fatal("worker not running")
		}
		time.Sleep(time.Millisecond)
	}
	if e := s.Close(); e != nil {
		t.Fatal(e)
	}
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
	deadline := time.Now().Add(8 * time.Second)
	for delivered := 0; delivered < events; {
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d delivered beside a dead endpoint", delivered, events)
		}
		time.Sleep(20 * time.Millisecond)
		ds, e := s.Deliveries(ctx, alive.ID)
		if e != nil {
			t.Fatal(e)
		}
		delivered = 0
		for _, d := range ds {
			if d.Status == "delivered" {
				delivered++
			}
		}
	}
	if n := asked.Load(); n != 1 {
		t.Fatalf("the dead endpoint was asked %d times at once", n)
	}
}
