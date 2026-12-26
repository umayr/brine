package webhooks

import (
	"bytes"
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

// The EventSink contract: a sink reports only the transport result, and
// sendOne alone turns it into stored delivery and attempt state.

type sinkFunc func(context.Context, sinkRequest) sinkResult

func (f sinkFunc) deliver(ctx context.Context, r sinkRequest) sinkResult { return f(ctx, r) }

type sinkFixture struct {
	s          *Service
	ep         Endpoint
	secret, id string
	created    time.Time
	now        time.Time
}

// newSinkFixture queues one delivery under a fixed clock.
func newSinkFixture(t *testing.T) *sinkFixture {
	t.Helper()
	f := &sinkFixture{s: testService(t, 10), created: time.Date(2026, 11, 26, 16, 0, 0, 0, time.UTC)}
	f.now = f.created
	f.s.now = func() time.Time { return f.now }
	f.ep, f.secret = testEndpoint(t, f.s)
	testutil.OK(t, f.s.Publish(context.Background(), testEvent("evt_sink")))
	testutil.OK(t, f.s.db.QueryRow("SELECT id FROM deliveries").Scan(&f.id))
	return f
}

func (f *sinkFixture) send(t *testing.T) {
	t.Helper()
	if sent, e := f.s.sendOne(context.Background()); !sent || e != nil {
		t.Fatalf("send %v %v", sent, e)
	}
}

type storedDelivery struct {
	status     string
	attempts   int
	httpStatus int
	category   string
}

// assertStored checks the delivery row and its attempt row. The attempt keeps
// the transport category even when the delivery is retired.
func (f *sinkFixture) assertStored(t *testing.T, want storedDelivery, attemptCategory string, took time.Duration) (next time.Time) {
	t.Helper()
	var got storedDelivery
	var nextAt, updated int64
	testutil.OK(t, f.s.db.QueryRow("SELECT status,attempts,http_status,error_category,next_at,updated FROM deliveries WHERE id=?", f.id).Scan(&got.status, &got.attempts, &got.httpStatus, &got.category, &nextAt, &updated))
	if got != want || updated != encodeTime(f.now) {
		t.Fatalf("delivery %+v updated %d, want %+v updated %d", got, updated, want, encodeTime(f.now))
	}
	var at, duration int64
	var status int
	var category string
	testutil.OK(t, f.s.db.QueryRow("SELECT at,duration,http_status,error_category FROM attempts WHERE delivery_id=? AND number=?", f.id, want.attempts).Scan(&at, &duration, &status, &category))
	if at != encodeTime(f.now) || duration != took.Milliseconds() || status != want.httpStatus || category != attemptCategory {
		t.Fatalf("attempt at=%d duration=%d status=%d category=%q", at, duration, status, category)
	}
	return time.UnixMilli(nextAt).UTC()
}

func TestSinkResultMapping(t *testing.T) {
	t.Parallel()
	const took = 250 * time.Millisecond
	rejected := func(status int, retry bool) sinkResult {
		return sinkResult{status: status, category: "receiver_rejected", retry: retry}
	}
	for _, tc := range []struct {
		name   string
		result sinkResult
		state  string
		delay  time.Duration // exact delay; zero with pending means backoff
	}{
		{"2xx", sinkResult{status: 204}, "delivered", 0},
		{"4xx", rejected(400, false), "exhausted", 0},
		{"408", rejected(408, true), "pending", 0},
		{"429", rejected(429, true), "pending", 0},
		{"5xx", rejected(503, true), "pending", 0},
		{"network", sinkResult{category: "network_unavailable", retry: true}, "pending", 0},
		{"destination denied", sinkResult{category: "destination_denied"}, "exhausted", 0},
		{"retry after beyond backoff", sinkResult{status: 429, category: "receiver_rejected", retry: true, retryAfter: time.Hour}, "pending", time.Hour},
		{"retry after within backoff", sinkResult{status: 429, category: "receiver_rejected", retry: true, retryAfter: time.Second}, "pending", 0},
		{"retry after without retry", sinkResult{status: 400, category: "receiver_rejected", retryAfter: time.Hour}, "exhausted", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSinkFixture(t)
			var payload []byte
			testutil.OK(t, f.s.db.QueryRow("SELECT payload FROM events WHERE id='evt_sink'").Scan(&payload))
			var key []byte
			f.s.sink = sinkFunc(func(_ context.Context, r sinkRequest) sinkResult {
				if r.url != f.ep.URL || r.deliveryID != f.id || !bytes.Equal(r.payload, payload) || string(r.key) != f.secret {
					t.Error("sink received a different delivery")
				}
				key = r.key
				f.now = f.now.Add(took)
				return tc.result
			})
			f.send(t)
			next := f.assertStored(t, storedDelivery{tc.state, 1, tc.result.status, tc.result.category}, tc.result.category, took)
			delay := next.Sub(f.now)
			switch {
			case tc.state != "pending":
				if delay != 0 {
					t.Fatal("terminal delivery scheduled", delay)
				}
			case tc.delay != 0:
				if delay != tc.delay {
					t.Fatal("delay", delay)
				}
			case delay < 30*time.Second || delay > 30*time.Second*5/4:
				t.Fatal("backoff", delay)
			}
			if len(key) == 0 || !bytes.Equal(key, make([]byte, len(key))) {
				t.Fatal("signing key not cleared after delivery")
			}
		})
	}
}

func TestSinkRetryExhaustion(t *testing.T) {
	t.Parallel()
	retry := sinkResult{status: 503, category: "receiver_rejected", retry: true}
	want := storedDelivery{"exhausted", 1, 503, "receiver_rejected"}
	answer := func(f *sinkFixture, during time.Duration) {
		f.s.sink = sinkFunc(func(context.Context, sinkRequest) sinkResult {
			f.now = f.now.Add(during)
			return retry
		})
	}

	t.Run("eighth attempt", func(t *testing.T) {
		f := newSinkFixture(t)
		answer(f, 0)
		for attempt := 1; attempt <= 8; attempt++ {
			if _, e := f.s.db.Exec("UPDATE deliveries SET next_at=0"); e != nil {
				t.Fatal(e)
			}
			f.send(t)
			state := "pending"
			if attempt == 8 {
				state = "exhausted"
			}
			f.assertStored(t, storedDelivery{state, attempt, 503, "receiver_rejected"}, "receiver_rejected", 0)
		}
	})
	t.Run("24 hours elapse during delivery", func(t *testing.T) {
		f := newSinkFixture(t)
		answer(f, 24*time.Hour)
		f.send(t)
		if next := f.assertStored(t, want, "receiver_rejected", 24*time.Hour); !next.Equal(f.now) {
			t.Fatal("exhausted delivery scheduled")
		}
	})
	t.Run("next attempt would pass 24 hours", func(t *testing.T) {
		f := newSinkFixture(t)
		f.now = f.created.Add(24*time.Hour - time.Second)
		answer(f, 0)
		f.send(t)
		// The computed time is stored even though it will not be used.
		if next := f.assertStored(t, want, "receiver_rejected", 0); !next.After(f.created.Add(24 * time.Hour)) {
			t.Fatal("unexpected next attempt", next)
		}
	})
}

func TestSinkEndpointRetiredDuringDelivery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, retire := range map[string]func(*sinkFixture) error{
		"secret rotated": func(f *sinkFixture) error {
			_, e := f.s.RotateSecret(ctx, f.ep.ID, f.ep.Version)
			return e
		},
		"url changed": func(f *sinkFixture) error {
			ep := f.ep
			ep.URL = "https://hooks.example.com/moved"
			_, _, e := f.s.SaveEndpoint(ctx, ep)
			return e
		},
		"endpoint deleted": func(f *sinkFixture) error { return f.s.DeleteEndpoint(ctx, f.ep.ID, f.ep.Version) },
	} {
		for _, result := range []sinkResult{{status: 204}, {category: "network_unavailable", retry: true}} {
			t.Run(name+"/"+http.StatusText(result.status)+result.category, func(t *testing.T) {
				f := newSinkFixture(t)
				f.s.sink = sinkFunc(func(context.Context, sinkRequest) sinkResult {
					if e := retire(f); e != nil {
						t.Error(e)
					}
					return result
				})
				f.send(t)
				f.assertStored(t, storedDelivery{"cancelled", 1, result.status, "endpoint_retired"}, result.category, 0)
			})
		}
	}
}

func TestSinkNotCalledWithoutSigningKey(t *testing.T) {
	t.Parallel()
	f := newSinkFixture(t)
	// Delivery and endpoint keep matching, but neither secret can be unsealed.
	for _, table := range []string{"endpoints", "deliveries"} {
		if _, e := f.s.db.Exec("UPDATE " + table + " SET secret=x'00'"); e != nil {
			t.Fatal(e)
		}
	}
	f.s.sink = sinkFunc(func(context.Context, sinkRequest) sinkResult {
		t.Error("sink called without a signing key")
		return sinkResult{}
	})
	f.send(t)
	f.assertStored(t, storedDelivery{"exhausted", 1, 0, "signing_unavailable"}, "signing_unavailable", 0)
}

func TestHTTPSinkValidatesDestinationAtSendTime(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	s.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Error("denied destination contacted")
		return nil, http.ErrServerClosed
	})}
	got := s.sink.deliver(context.Background(), sinkRequest{url: "https://127.0.0.1/events"})
	if got != (sinkResult{category: "destination_denied"}) {
		t.Fatalf("got %+v", got)
	}
}
