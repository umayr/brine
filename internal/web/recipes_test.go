package web

import (
	"context"
	"errors"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

type keepsNoDetails struct{ store.RecipeStore }

func (keepsNoDetails) UpdateMeta(string, string, string, string) (*store.Recipe, error) {
	return nil, errors.New("synthetic")
}

// The text and the details of a recipe are two files. When only the text was
// saved, the answer says so.
func TestASavedRecipeTextIsNotReportedAsNothingSaved(t *testing.T) {
	t.Parallel()
	recipes := testutil.Recipes(t, "")
	if _, err := recipes.Create("Box", "", "", "old"); err != nil {
		t.Fatal(err)
	}
	h := newHandler(t, Deps{Recipes: keepsNoDetails{recipes}})
	r := httptest.NewRequest("PUT", "/", strings.NewReader(url.Values{"name": {"Crate"}, "body": {"new"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	route := chi.NewRouteContext()
	route.URLParams.Add("slug", "box")
	w := httptest.NewRecorder()
	h.catalog.recipeUpdate(w, r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, route)))
	if got, _ := recipes.Get("box"); got.Body != "new" || !strings.Contains(w.Body.String(), "The text was saved, but") {
		t.Errorf("%q, answered %s", got.Body, w.Body)
	}
}
