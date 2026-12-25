package web

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/store"
)

func TestNestedDiscoveryFailureKeepsRootEditor(t *testing.T) {
	dir := t.TempDir()
	st, err := store.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("test", "root content"); err != nil {
		t.Fatal(err)
	}
	// More files than the search looks at.
	for i := range 4097 {
		if err := os.WriteFile(filepath.Join(dir, "stacks", "test", fmt.Sprint("private-", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	h := newHandler(t, Deps{Stacks: st, Recipes: testRecipes(t)})
	r := httptest.NewRequest("GET", "/", nil)
	route := chi.NewRouteContext()
	route.URLParams.Add("name", "test")
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, route))
	w := httptest.NewRecorder()
	h.editor.stackEditor(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Nested module list unavailable") || !strings.Contains(w.Body.String(), "root content") || strings.Contains(w.Body.String(), "private-") {
		t.Fatalf("editor: %d %s", w.Code, w.Body.String())
	}
}
