package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

func TestStackListDiagnostic(t *testing.T) {
	const sentinel = "SYNTHETIC_PRIVATE_STACK_LIST_ERROR"
	for _, tc := range []struct {
		name   string
		stacks []*store.Stack
		status int
		want   string
	}{
		{"store failure", nil, http.StatusInternalServerError, `{"error":"Stack list unavailable; check local stack storage"}`},
		{"empty list", nil, http.StatusOK, "[]"},
		{"stack metadata", []*store.Stack{{Name: "demo"}}, http.StatusOK, `"entrypoint":"compose.pkl"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := chi.NewRouter()
			st := testutil.Stacks(t, filepath.Join(t.TempDir(), sentinel), tc.stacks...)
			if tc.name == "store failure" {
				testutil.Unlisted(t, st)
			}
			Mount(router, nil, st, nil, nil, httpx.Timeouts{}, 0)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/stacks", nil))
			if w.Code != tc.status || w.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("status/type = %d %q, want %d application/json", w.Code, w.Header().Get("Content-Type"), tc.status)
			}
			if tc.status != http.StatusOK && strings.Contains(w.Body.String(), sentinel) {
				t.Fatal("stack list returned the synthetic private store error")
			}
			if got := strings.TrimSpace(w.Body.String()); got != tc.want && (tc.stacks == nil || !strings.Contains(got, tc.want)) {
				t.Errorf("body = %q, want %q", got, tc.want)
			}
		})
	}
}
