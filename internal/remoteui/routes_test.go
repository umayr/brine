package remoteui

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProtectedRoutesBoundsBeforeAuthAndRemovesSSHPaths(t *testing.T) {
	a, f, _, cookie, _ := setup(t)
	reads, err := New(f, a)
	if err != nil {
		t.Fatal(err)
	}
	routes, err := ProtectedRoutes(reads)
	if err != nil {
		t.Fatal(err)
	}
	body := &countReader{r: strings.NewReader("_csrf=" + strings.Repeat("a", 1<<20))}
	req := httptest.NewRequest("POST", "/remote/logs", body)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	routes.ServeHTTP(&deadlineRecorder{w}, req)
	if body.n > 32<<10+1 || f.logCalls != 0 || w.Code == 200 {
		t.Fatalf("unbounded request: n=%d status=%d", body.n, w.Code)
	}
	req = httptest.NewRequest("GET", "/remote/inventory?host=host", nil)
	req.Header.Set("Authorization", "Bearer token")
	w = httptest.NewRecorder()
	routes.ServeHTTP(&deadlineRecorder{w}, req)
	if w.Code == 200 {
		t.Fatal("bearer remote read accepted")
	}
	// SSH enrollment and environment reveal were removed; nothing answers them,
	// even for an authenticated browser session.
	for _, tc := range []struct{ method, path string }{
		{"GET", "/remote/enrollment"}, {"POST", "/remote/enrollment/review"}, {"POST", "/remote/enrollment/approve"},
		{"GET", "/remote/enroll"}, {"GET", "/remote/review?host=h"},
		{"POST", "/remote/reveal"}, {"POST", "/remote/reveal/review"}, {"POST", "/remote/reveal/approve"},
	} {
		req = httptest.NewRequest(tc.method, tc.path, strings.NewReader(""))
		req.AddCookie(cookie)
		w = httptest.NewRecorder()
		routes.ServeHTTP(&deadlineRecorder{w}, req)
		if w.Code != 404 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: status %d", tc.method, tc.path, w.Code)
		}
	}
	if len(f.audits) != 0 {
		t.Fatal("removed route reached the backend")
	}
}
