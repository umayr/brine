package remoteui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
)

const fleetUnavailable = "fleet-unavailable"
const fleetEmpty = "fleet-empty"
const fleetPopulated = "fleet-populated"

type fleetBackend struct {
	*fake
	acquired, inventories []string
}

func (b *fleetBackend) Hosts(context.Context) ([]Host, error) {
	return []Host{{ID: fleetUnavailable, Name: "Unavailable", State: "ready"}, {ID: fleetEmpty, Name: "Empty", State: "ready"}, {ID: fleetPopulated, Name: "Populated", State: "ready"}}, nil
}
func (b *fleetBackend) AcquireRead(ctx context.Context, id string) (context.Context, func() error, error) {
	b.acquired = append(b.acquired, id)
	switch id {
	case fleetUnavailable:
		return nil, nil, errors.New("unavailable")
	case fleetEmpty, fleetPopulated:
		return ctx, func() error { return nil }, nil
	default:
		return nil, nil, errors.New("unknown target")
	}
}
func (b *fleetBackend) Inventory(_ context.Context, id string) ([]Container, error) {
	b.inventories = append(b.inventories, id)
	switch id {
	case fleetEmpty:
		return []Container{}, nil
	case fleetPopulated:
		return []Container{{ID: testID, Name: "synthetic-app", Stack: "synthetic"}}, nil
	default:
		return nil, errors.New("unexpected target")
	}
}

func TestFleetIsolation(t *testing.T) {
	a, cookie := fleetAuth(t)
	b := &fleetBackend{fake: &fake{}}
	h, err := New(b, a)
	if err != nil {
		t.Fatal(err)
	}
	run := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.Protected().ServeHTTP(w, r)
		return w
	}
	index := run("/remote")
	if index.Code != 200 {
		t.Fatalf("index status %d", index.Code)
	}
	for _, id := range []string{fleetUnavailable, fleetEmpty, fleetPopulated} {
		if !strings.Contains(index.Body.String(), id) {
			t.Fatalf("index missing %s", id)
		}
	}
	if len(b.acquired) != 0 || len(b.inventories) != 0 {
		t.Fatal("index queried inventory")
	}
	w := run("/remote/inventory?host=" + fleetUnavailable)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "container list is unknown") || strings.Contains(w.Body.String(), "Verified inventory returned no") || strings.Contains(w.Body.String(), "synthetic-app") {
		t.Fatalf("outage %d %s", w.Code, w.Body.String())
	}
	w = run("/remote/inventory?host=" + fleetEmpty)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Verified inventory returned no Dill-managed containers") {
		t.Fatalf("empty %d %s", w.Code, w.Body.String())
	}
	w = run("/remote/inventory?host=" + fleetPopulated)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "synthetic-app") {
		t.Fatalf("populated %d %s", w.Code, w.Body.String())
	}
	for _, id := range []string{"unknown", "%2Fbad"} {
		if w = run("/remote/inventory?host=" + id); w.Code != 503 {
			t.Fatalf("invalid %q status %d", id, w.Code)
		}
	}
	want := []string{fleetUnavailable, fleetEmpty, fleetPopulated, "unknown", "/bad"}
	if !fleetStringsEqual(b.acquired, want) {
		t.Fatalf("acquired %v", b.acquired)
	}
	if !fleetStringsEqual(b.inventories, []string{fleetEmpty, fleetPopulated}) {
		t.Fatalf("inventory calls %v", b.inventories)
	}
}

func TestFleetBrowserFixture(t *testing.T) {
	out := os.Getenv("BRINE_FLEET_FIXTURE")
	if out == "" {
		t.Skip("fixture path not requested")
	}
	state := os.Getenv("BRINE_FLEET_STATE")
	a, cookie := fleetAuth(t)
	b := &fleetBackend{fake: &fake{}}
	h, err := New(b, a)
	if err != nil {
		t.Fatal(err)
	}
	path := "/remote"
	switch state {
	case "index":
	case "unavailable":
		path = "/remote/inventory?host=" + fleetUnavailable
	case "empty":
		path = "/remote/inventory?host=" + fleetEmpty
	case "populated":
		path = "/remote/inventory?host=" + fleetPopulated
	default:
		t.Fatalf("invalid fixture state %q", state)
	}
	r := httptest.NewRequest("GET", path, nil)
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.Protected().ServeHTTP(w, r)
	if err := os.WriteFile(out, w.Body.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
}
func fleetAuth(t *testing.T) (*auth.Authenticator, *http.Cookie) {
	t.Helper()
	a, err := auth.New(auth.Config{User: "admin", Password: "secret", APIToken: "token"})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/login", strings.NewReader("user=admin&password=secret"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	a.HandleLogin(w, r)
	return a, w.Result().Cookies()[0]
}
func fleetStringsEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
