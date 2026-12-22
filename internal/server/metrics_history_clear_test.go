package server

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/metricshistory"
)

// The API previews and clears history older than an age, for one host or all
// of them. It is owner-only, audited with the scope and the count, refuses bad
// input, and reports a failed clear as a failure.
func TestMetricsHistoryClearAPI(t *testing.T) {
	const hostA, hostB = "aa00aa00aa00aa00", "bb00bb00bb00bb00"
	s := auditServer(t)
	store, err := metricshistory.Open(filepath.Join(t.TempDir(), metricshistory.FileName), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	s.history = store
	s.web.SetMetricsHistory(store)
	now := time.Now().UTC()
	old, cpu := now.AddDate(0, 0, -100), 0.5
	for i := range 2 {
		store.Record(hostA, metricshistory.Sample{At: old.Add(time.Duration(i) * time.Minute), CPU: &cpu})
		store.Record(hostB, metricshistory.Sample{At: old.Add(time.Duration(i) * time.Minute), CPU: &cpu})
	}
	store.Record(hostA, metricshistory.Sample{At: now.Add(-time.Hour), CPU: &cpu})

	call := func(method, target, body string, token string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.RemoteAddr = "192.0.2.7:4242"
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, req)
		return w
	}

	// A preview counts the rows and deletes nothing.
	preview := call("GET", "/api/metrics-history/clear?host="+hostA+"&older_than_days=30", "", auditToken)
	if preview.Code != http.StatusOK || !strings.Contains(preview.Body.String(), `"samples":2`) {
		t.Fatalf("preview: %d %s", preview.Code, preview.Body)
	}
	if n, _ := store.Preview(t.Context(), hostA, now.AddDate(0, 0, -30)); n.Samples != 2 {
		t.Fatalf("a preview deleted rows: %d left", n.Samples)
	}

	// Bad input is refused and nothing is deleted.
	for _, tc := range []struct{ method, target, body string }{
		{"GET", "/api/metrics-history/clear?host=" + hostA + "&older_than_days=0", ""},
		{"GET", "/api/metrics-history/clear?host=" + hostA + "&older_than_days=many", ""},
		{"POST", "/api/metrics-history/clear", `{"host":"` + hostA + `","older_than_days":99999}`},
		{"POST", "/api/metrics-history/clear", `{"host":"dd00dd00dd00dd00","older_than_days":30}`},
		{"POST", "/api/metrics-history/clear", `not json`},
		{"POST", "/api/metrics-history/clear", `{"hots":"` + hostA + `","older_than_days":30}`},
		{"POST", "/api/metrics-history/clear", `{"older_than_days":30}{}`},
	} {
		if w := call(tc.method, tc.target, tc.body, auditToken); w.Code != http.StatusBadRequest {
			t.Errorf("%s %s %s: %d", tc.method, tc.target, tc.body, w.Code)
		}
	}

	// Anonymous callers are refused.
	if w := call("POST", "/api/metrics-history/clear", `{"host":"`+hostA+`","older_than_days":30}`, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous clear: %d", w.Code)
	}

	// The owner clears one host; the other host keeps its rows.
	done := call("POST", "/api/metrics-history/clear", `{"host":"`+hostA+`","older_than_days":30}`, auditToken)
	if done.Code != http.StatusOK || !strings.Contains(done.Body.String(), `"deleted":2`) {
		t.Fatalf("clear: %d %s", done.Code, done.Body)
	}
	if n, _ := store.Preview(t.Context(), hostA, now.AddDate(0, 0, -30)); n.Samples != 0 {
		t.Fatalf("host A's old rows left: %d", n.Samples)
	}
	if n, _ := store.Preview(t.Context(), hostB, now.AddDate(0, 0, -30)); n.Samples != 2 {
		t.Fatalf("host B lost rows: %d left", n.Samples)
	}
	if n, _ := store.Preview(t.Context(), hostA, now); n.Samples != 1 {
		t.Fatalf("host A's recent row was deleted: %d", n.Samples)
	}

	// The audit entry holds the scope and the count.
	page, err := s.audit.Read("metrics-history.clear", 0, 10)
	if err != nil || len(page.Entries) == 0 {
		t.Fatalf("no audit entry: %v", err)
	}
	entry := page.Entries[0]
	if entry.Object != "host "+hostA || !slices.Contains(entry.Options, "older=30d") || !slices.Contains(entry.Options, "deleted=2") {
		t.Fatalf("audit entry: %+v", entry)
	}

	// A failed clear is a 500, not a success.
	s.history = metricshistory.Failed{Path: "/synthetic/metrics-history.db", Reason: "Recording never began."}
	if w := call("POST", "/api/metrics-history/clear", `{"older_than_days":30}`, auditToken); w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "/synthetic") {
		t.Fatalf("failed history: %d %s", w.Code, w.Body)
	}

	// History off is a 404.
	s.history = nil
	if w := call("POST", "/api/metrics-history/clear", `{"older_than_days":30}`, auditToken); w.Code != http.StatusNotFound {
		t.Fatalf("history off: %d", w.Code)
	}
}
