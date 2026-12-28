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

	"github.com/umayr/brine/internal/testutil"
)

func TestNestedDiscoveryFailureKeepsRootEditor(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st := testutil.Stacks(t, dir)
	testutil.Create(t, st, "test", "root content")
	// More files than the search looks at.
	for i := range 4097 {
		testutil.OK(t, os.WriteFile(filepath.Join(dir, "stacks", "test", fmt.Sprint("private-", i)), nil, 0600))
	}
	h := newHandler(t, Deps{Stacks: st, Recipes: testutil.Recipes(t, "")})
	r := httptest.NewRequest("GET", "/", nil)
	route := chi.NewRouteContext()
	route.URLParams.Add("host", "local")
	route.URLParams.Add("name", "test")
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, route))
	w := httptest.NewRecorder()
	h.editor.stackEditor(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Files not listed") || !strings.Contains(w.Body.String(), "root content") || strings.Contains(w.Body.String(), "private-") {
		t.Fatalf("editor: %d %s", w.Code, w.Body.String())
	}
}
