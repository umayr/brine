package audit

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/store"
)

// Two stacks whose names and IDs are crossed: each entry has the ID of the one
// that had the name, also once it is deleted.
func TestAnEntryHasTheStacksIDBesideItsName(t *testing.T) {
	log := Open(t.TempDir(), 1<<20)
	ids := map[string]store.StackID{"a": "b", "b": "a"}
	log.SetStacks(func(string) string { return "local" }, func(_, name string) store.StackID { return ids[name] })
	r := chi.NewRouter()
	r.Delete("/api/stacks/{host}/{name}", func(_ http.ResponseWriter, req *http.Request) { delete(ids, chi.URLParam(req, "name")) })
	r.Post("/api/stacks", func(_ http.ResponseWriter, req *http.Request) { NoteTarget(req.Context(), "", "b", "") })
	h := Middleware(log, r)(r)
	for _, req := range []*http.Request{httptest.NewRequest("DELETE", "/api/stacks/local/a", nil), httptest.NewRequest("POST", "/api/stacks", nil)} {
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	page, err := log.Read("", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]store.StackID{}
	for _, e := range page.Entries {
		got[e.Stack] = e.StackID
	}
	if len(got) != 2 || got["a"] != "b" || got["b"] != "a" {
		t.Fatal(got)
	}
}
