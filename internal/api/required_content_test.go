package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// A save that does not name its content changes nothing, and one that names it
// as empty saves an empty file.
func TestAPISaveNeedsItsContent(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "demo", "a")
	recipes, err := store.NewFSRecipeStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	snippet, err := recipes.Create("Web", "", "", "a")
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	mount(t, r, Deps{Stacks: st, Recipes: recipes})
	send := func(method, path, body string) (int, string) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w.Code, w.Body.String()
	}
	stored := func() (string, string) {
		t.Helper()
		content, err := st.ReadPkl("demo")
		if err != nil {
			t.Fatal(err)
		}
		recipe, err := recipes.Get(snippet.Slug)
		if err != nil {
			t.Fatal(err)
		}
		return content, recipe.Body
	}
	history := func() string {
		t.Helper()
		code, body := send(http.MethodGet, "/api/stacks/local/demo/versions", "")
		if code != http.StatusOK {
			t.Fatalf("versions: %d %s", code, body)
		}
		return body
	}
	// So that there is a history to keep.
	if code, body := send(http.MethodPut, "/api/stacks/local/demo", `{"pkl_content":"b"}`); code != http.StatusOK {
		t.Fatalf("save: %d %s", code, body)
	}
	versions := history()
	if !strings.Contains(versions, `"number":`) {
		t.Fatalf("no version was kept: %s", versions)
	}

	for _, c := range []struct{ path, key string }{
		{"/api/stacks/local/demo", "pkl_content"},
		{"/api/stacks/local/demo/files/compose.pkl", "content"},
		{"/api/recipes/" + snippet.Slug, "body"},
	} {
		for _, body := range []string{`{"pkl_contnet":"c"}`, `{}`, `{"` + c.key + `":null}`} {
			code, answer := send(http.MethodPut, c.path, body)
			if code != http.StatusBadRequest || !strings.Contains(answer, c.key+" is required") {
				t.Fatalf("%s %s: %d %s", c.path, body, code, answer)
			}
			if content, recipe := stored(); content != "b" || recipe != "a" {
				t.Fatalf("%s %s: stored %q and %q", c.path, body, content, recipe)
			}
			if after := history(); after != versions {
				t.Fatalf("%s %s: history is %s, was %s", c.path, body, after, versions)
			}
		}
	}

	for path, body := range map[string]string{
		"/api/stacks/local/demo":                   `{"pkl_content":""}`,
		"/api/stacks/local/demo/files/compose.pkl": `{"content":""}`,
		"/api/recipes/" + snippet.Slug:             `{"body":""}`,
	} {
		if code, answer := send(http.MethodPut, path, body); code >= 300 {
			t.Fatalf("%s %s: %d %s", path, body, code, answer)
		}
	}
	if content, recipe := stored(); content != "" || recipe != "" {
		t.Fatalf("stored %q and %q", content, recipe)
	}
}
