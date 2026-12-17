package agentclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
)

const rcID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func resetRestartSupport(t *testing.T) {
	t.Helper()
	restartSupport.Lock()
	restartSupport.unsupported = map[string]bool{}
	restartSupport.Unlock()
	t.Cleanup(func() {
		restartSupport.Lock()
		restartSupport.unsupported = map[string]bool{}
		restartSupport.Unlock()
	})
}

func item(extra string) string {
	return `{"id":"` + rcID + `","name":"n","stack":"s","service":"v","state":"running","image":"i"` + extra + `}`
}
func pageJSON(items string) string {
	return `{"items":[` + items + `],"nextCursor":null,"observedAt":"2025-01-01T00:00:00Z"}`
}
func fail(w http.ResponseWriter, r *http.Request, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"version":"brine.agent.read/1","requestId":%q,"error":{"code":%q,"message":"x","retryable":false}}`, r.Header.Get("X-Request-Id"), code)
}

// recorder answers each request with the next scripted handler and records bodies.
type recorder struct {
	mu     sync.Mutex
	bodies []string
	steps  []func(w http.ResponseWriter, r *http.Request)
}

func (rc *recorder) handler(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	rc.mu.Lock()
	n := len(rc.bodies)
	rc.bodies = append(rc.bodies, string(b))
	rc.mu.Unlock()
	if n >= len(rc.steps) {
		fail(w, r, 500, "INTERNAL")
		return
	}
	rc.steps[n](w, r)
}
func ok(body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) { reply(w, r, body) }
}
func errStep(status int, code string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) { fail(w, r, status, code) }
}

const plainBody = `{"cursor":null,"limit":5}`
const optBody = `{"cursor":null,"limit":5,"restartCount":true}`

func TestRestartCountsHonoured(t *testing.T) {
	resetRestartSupport(t)
	rec := &recorder{steps: []func(http.ResponseWriter, *http.Request){ok(pageJSON(item(`,"restartCount":0`)))}}
	c := testClient(t, rec.handler)
	p, err := c.InventoryWithRestartCounts(context.Background(), testEpoch, nil, 5)
	if err != nil || len(p.Items) != 1 || p.RestartFallback != "" {
		t.Fatal(p, err)
	}
	if rec.bodies[0] != optBody {
		t.Fatalf("body %s", rec.bodies[0])
	}
	if !p.Items[0].RestartReported || p.Items[0].RestartCount == nil || *p.Items[0].RestartCount != 0 {
		t.Fatalf("measured zero lost: %+v", p.Items[0])
	}
}

func TestRestartCountsNullIsNotZero(t *testing.T) {
	resetRestartSupport(t)
	two := item(`,"restartCount":null`)
	rec := &recorder{steps: []func(http.ResponseWriter, *http.Request){ok(pageJSON(two))}}
	c := testClient(t, rec.handler)
	p, err := c.InventoryWithRestartCounts(context.Background(), testEpoch, nil, 5)
	if err != nil || !p.Items[0].RestartReported || p.Items[0].RestartCount != nil {
		t.Fatal(p, err)
	}
}

func TestRestartCountsStrictWire(t *testing.T) {
	big := fmt.Sprint(uint64(1)<<53 - 1)
	for name, tc := range map[string]struct {
		extra string
		want  bool
	}{
		"max safe":  {`,"restartCount":` + big, true},
		"unsafe":    {`,"restartCount":9007199254740992`, false},
		"negative":  {`,"restartCount":-1`, false},
		"fraction":  {`,"restartCount":1.5`, false},
		"string":    {`,"restartCount":"3"`, false},
		"missing":   {``, false},
		"duplicate": {`,"restartCount":1,"restartCount":2`, false},
		"unknown":   {`,"restartCount":1,"other":1`, false},
	} {
		t.Run(name, func(t *testing.T) {
			resetRestartSupport(t)
			rec := &recorder{steps: []func(http.ResponseWriter, *http.Request){ok(pageJSON(item(tc.extra)))}}
			c := testClient(t, rec.handler)
			_, err := c.InventoryWithRestartCounts(context.Background(), testEpoch, nil, 5)
			if (err == nil) != tc.want {
				t.Fatalf("err=%v want ok=%v", err, tc.want)
			}
		})
	}
}

func TestRestartMemberRejectedWhenNotRequested(t *testing.T) {
	resetRestartSupport(t)
	rec := &recorder{steps: []func(http.ResponseWriter, *http.Request){ok(pageJSON(item(`,"restartCount":1`)))}}
	c := testClient(t, rec.handler)
	if _, err := c.Inventory(context.Background(), testEpoch, nil, 5); !errors.Is(err, ErrProtocol) {
		t.Fatal("unrequested restartCount accepted:", err)
	}
	if rec.bodies[0] != plainBody {
		t.Fatalf("plain request changed: %s", rec.bodies[0])
	}
}

func TestRestartCounts400FallsBackAndCaches(t *testing.T) {
	for _, status := range []struct {
		code string
		http int
	}{{"INVALID_REQUEST", 400}, {"UNSUPPORTED", 501}} {
		t.Run(status.code, func(t *testing.T) {
			resetRestartSupport(t)
			rec := &recorder{steps: []func(http.ResponseWriter, *http.Request){
				errStep(status.http, status.code),
				ok(pageJSON(item(``))),
				ok(pageJSON(item(``))),
			}}
			c := testClient(t, rec.handler)
			p, err := c.InventoryWithRestartCounts(context.Background(), testEpoch, nil, 5)
			if err != nil || p.RestartFallback != "unsupported" || p.Items[0].RestartReported || p.Items[0].RestartCount != nil {
				t.Fatal(p, err)
			}
			if len(rec.bodies) != 2 || rec.bodies[0] != optBody || rec.bodies[1] != plainBody {
				t.Fatalf("one retry without the opt-in expected: %v", rec.bodies)
			}
			// Remembered: the next request is byte-identical to a plain inventory request.
			p, err = c.InventoryWithRestartCounts(context.Background(), testEpoch, nil, 5)
			if err != nil || p.Items[0].RestartReported || len(rec.bodies) != 3 || rec.bodies[2] != plainBody {
				t.Fatal(p, err, rec.bodies)
			}
		})
	}
}

func TestRestartCountsEpochChangeResetsCache(t *testing.T) {
	resetRestartSupport(t)
	rec := &recorder{steps: []func(http.ResponseWriter, *http.Request){errStep(400, "INVALID_REQUEST"), ok(pageJSON(item(``)))}}
	c := testClient(t, rec.handler)
	if _, err := c.InventoryWithRestartCounts(context.Background(), testEpoch, nil, 5); err != nil {
		t.Fatal(err)
	}
	if !c.restartUnsupported(testEpoch) {
		t.Fatal("not remembered")
	}
	if c.restartUnsupported("BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB") {
		t.Fatal("a different epoch inherited the cache")
	}
}

func TestRestartCounts413RetriesPageWithoutCaching(t *testing.T) {
	resetRestartSupport(t)
	rec := &recorder{steps: []func(http.ResponseWriter, *http.Request){
		errStep(413, "LIMIT_EXCEEDED"),
		ok(pageJSON(item(``))),
		ok(pageJSON(item(`,"restartCount":4`))),
	}}
	c := testClient(t, rec.handler)
	p, err := c.InventoryWithRestartCounts(context.Background(), testEpoch, nil, 5)
	if err != nil || p.RestartFallback != "limit" || p.Items[0].RestartReported {
		t.Fatal(p, err)
	}
	if c.restartUnsupported(testEpoch) {
		t.Fatal("413 must not be remembered as unsupported")
	}
	// The next poll opts in again.
	p, err = c.InventoryWithRestartCounts(context.Background(), testEpoch, nil, 5)
	if err != nil || !p.Items[0].RestartReported || *p.Items[0].RestartCount != 4 || rec.bodies[2] != optBody {
		t.Fatal(p, err, rec.bodies)
	}
}

func TestRestartCountsRetryIsBoundedToOnePerPage(t *testing.T) {
	resetRestartSupport(t)
	rec := &recorder{steps: []func(http.ResponseWriter, *http.Request){errStep(400, "INVALID_REQUEST"), errStep(400, "INVALID_REQUEST"), ok(pageJSON(item(``)))}}
	c := testClient(t, rec.handler)
	if _, err := c.InventoryWithRestartCounts(context.Background(), testEpoch, nil, 5); err == nil {
		t.Fatal("second rejection must fail")
	}
	if len(rec.bodies) != 2 {
		t.Fatalf("more than one retry: %v", rec.bodies)
	}
	if _, err := c.Inventory(context.Background(), testEpoch, nil, 5); err == nil {
		t.Fatal("client must be retired after the failed retry")
	}
}

func TestRestartCountsOtherErrorsRetireTheProof(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{{403, "UNAUTHORIZED"}, {429, "BUSY"}, {500, "INTERNAL"}, {400, "LIMIT_EXCEEDED"}, {413, "INVALID_REQUEST"}} {
		resetRestartSupport(t)
		rec := &recorder{steps: []func(http.ResponseWriter, *http.Request){errStep(tc.status, tc.code), ok(pageJSON(item(``)))}}
		c := testClient(t, rec.handler)
		if _, err := c.InventoryWithRestartCounts(context.Background(), testEpoch, nil, 5); err == nil {
			t.Fatalf("%d %s accepted", tc.status, tc.code)
		}
		if len(rec.bodies) != 1 {
			t.Fatalf("%d %s retried: %v", tc.status, tc.code, rec.bodies)
		}
		if _, err := c.Inventory(context.Background(), testEpoch, nil, 5); err == nil {
			t.Fatalf("%d %s left the proof usable", tc.status, tc.code)
		}
	}
}

func TestRestartCountsMalformedKeptErrorRetires(t *testing.T) {
	resetRestartSupport(t)
	rec := &recorder{steps: []func(http.ResponseWriter, *http.Request){func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(400)
	}, ok(pageJSON(item(``)))}}
	c := testClient(t, rec.handler)
	if _, err := c.InventoryWithRestartCounts(context.Background(), testEpoch, nil, 5); err == nil || len(rec.bodies) != 1 {
		t.Fatal(err, rec.bodies)
	}
	if _, err := c.Inventory(context.Background(), testEpoch, nil, 5); err == nil {
		t.Fatal("proof left usable")
	}
}
