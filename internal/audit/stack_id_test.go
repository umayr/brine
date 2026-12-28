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

// A request that makes several stacks names each in its own entry.
func TestEachStackOfSeveralHasItsOwnName(t *testing.T) {
	log := Open(t.TempDir(), 1<<20)
	log.SetStacks(nil, func(host, name string) store.StackID { return store.StackID(host + "_" + name) })
	r := chi.NewRouter()
	r.Post("/api/stacks", func(_ http.ResponseWriter, req *http.Request) {
		for _, name := range []string{"first", "second"} {
			NoteMade(req.Context(), "h1", name, store.StackID("h1_"+name))
			NoteEach(req.Context(), "h1", name, true)
		}
	})
	Middleware(log, r)(r).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/stacks", nil))
	page, err := log.Read("", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range page.Entries {
		if e.Host != "h1" || e.Stack != e.Object || e.StackID != store.StackID("h1_"+e.Object) {
			t.Errorf("%s: stack %q %q on %q", e.Object, e.Stack, e.StackID, e.Host)
		}
	}
	if len(page.Entries) != 2 {
		t.Errorf("%d entries", len(page.Entries))
	}
}
