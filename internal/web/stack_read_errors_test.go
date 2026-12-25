package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

func TestStackPagesFailClosedOnReadErrors(t *testing.T) {
	for _, tc := range []struct{ page, file, query string }{
		{"detail", "repo", ""}, {"editor", "compose.pkl", ""}, {"editor", "compose.pkl", "?file=other.pkl"}, {"editor", "other.pkl", "?file=other.pkl"},
	} {
		t.Run(tc.page+tc.query+"/"+tc.file, func(t *testing.T) {
			stack := &store.Stack{Name: "demo"}
			if tc.file == "repo" {
				stack.Git = &store.GitSource{}
			}
			st := testutil.Stacks(t, filepath.Join(t.TempDir(), "private diagnostic"), stack)
			if err := st.WriteFile("demo", "other.pkl", "content"); err != nil {
				t.Fatal(err)
			}
			testutil.Unreadable(t, st, "demo", tc.file)
			h := newHandler(t, Deps{Stacks: st, Recipes: testRecipes(t), Git: git.New()})
			r := httptest.NewRequest(http.MethodGet, "/"+tc.query, nil)
			route := chi.NewRouteContext()
			route.URLParams.Add("name", "demo")
			r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, route))
			w := httptest.NewRecorder()
			if tc.page == "detail" {
				h.stacks.stackDetail(w, r)
			} else {
				h.editor.stackEditor(w, r)
			}
			if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "private diagnostic") {
				t.Fatalf("unexpected response: %d %s", w.Code, w.Body.String())
			}
		})
	}
}
