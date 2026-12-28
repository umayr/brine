package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

func TestStackReadPreservesEmptyEntrypointContent(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "empty", "")
	router := chi.NewRouter()
	mount(t, router, Deps{Stacks: st})
	for _, tc := range []struct{ path, field string }{
		{"/api/stacks/local/empty/files/compose.pkl", "content"},
		{"/api/stacks/local/empty", "pkl_content"},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s returned %d, want 200", tc.path, w.Code)
		}
		var body map[string]json.RawMessage
		testutil.OK(t, json.Unmarshal(w.Body.Bytes(), &body))
		if got := string(body[tc.field]); got != `""` {
			t.Errorf("GET %s field %s = %q, want an explicit empty string", tc.path, tc.field, got)
		}
	}
}

func TestStackReadEndpointsReportEffectiveEntrypoint(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	st := testutil.Stacks(t, root)
	const legacyPkl = "// synthetic legacy entrypoint\n"
	legacy, err := st.Create("legacy", legacyPkl)
	if err != nil {
		t.Fatal(err)
	}
	legacyMetadataPath := filepath.Join(filepath.Dir(legacy.PklPath), "meta.json")
	// Older local stack metadata can omit the entrypoint; compose.pkl is still readable.
	legacyMetadata := []byte(`{"name":"legacy","pkl_path":"/old/workspace/compose.pkl"}`)
	testutil.OK(t, os.WriteFile(legacyMetadataPath, legacyMetadata, 0600))
	testutil.Create(t, st, "explicit", "// default\n")
	testutil.OK(t, st.WriteFile("explicit", "chosen.pkl", "// chosen\n"))
	testutil.OK(t, st.SetEntrypoint("explicit", "chosen.pkl"))
	router := chi.NewRouter()
	mount(t, router, Deps{Stacks: st})
	get := func(path string, dst any) {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s returned %d, want 200", path, w.Code)
		}
		testutil.OK(t, json.Unmarshal(w.Body.Bytes(), dst))
	}
	var detail stackResponse
	get("/api/stacks/local/legacy", &detail)
	if detail.Entrypoint != "compose.pkl" || detail.PklPath != legacy.PklPath {
		t.Errorf("legacy detail entrypoint = %q, path = %q", detail.Entrypoint, detail.PklPath)
	}
	if detail.PklContent == nil || *detail.PklContent != legacyPkl {
		t.Error("legacy detail did not preserve entrypoint content")
	}
	var listing []store.Stack
	get("/api/stacks/", &listing)
	entries := make(map[string]string)
	for _, stack := range listing {
		entries[stack.Name] = stack.Entrypoint
	}
	if entries["legacy"] != "compose.pkl" || entries["explicit"] != "chosen.pkl" {
		t.Errorf("listing entrypoints = %v", entries)
	}
	if got, err := os.ReadFile(legacyMetadataPath); err != nil || !bytes.Equal(got, legacyMetadata) {
		t.Fatal("reading metadata rewrote the legacy file")
	}
}
