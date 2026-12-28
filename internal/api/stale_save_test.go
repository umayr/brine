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

// If-Match is optional; when sent, a save of content made from something else
// is refused.
func TestAPIRefusesAStaleSave(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "demo", "a")
	r := chi.NewRouter()
	mount(t, r, Deps{Stacks: st})
	for _, c := range []struct{ path, body, kind string }{
		{"/api/stacks/local/demo", `{"pkl_content":"b"}`, "application/json"},
		{"/api/stacks/local/demo/files/compose.pkl", `{"content":"c"}`, "application/json"},
		{"/api/stacks/local/demo/files/compose.pkl", "d", "application/octet-stream"},
	} {
		before, err := st.ReadPkl("demo")
		if err != nil {
			t.Fatal(err)
		}
		put := func(match string) int {
			req := httptest.NewRequest(http.MethodPut, c.path, strings.NewReader(c.body))
			req.Header.Set("Content-Type", c.kind)
			if match != "" {
				req.Header.Set("If-Match", `"`+match+`"`)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			return w.Code
		}
		if code := put(store.ContentHash([]byte("something else"))); code != http.StatusPreconditionFailed {
			t.Fatalf("%s: stale save: %d", c.path, code)
		}
		if after, _ := st.ReadPkl("demo"); after != before {
			t.Fatalf("%s: a refused save wrote %q", c.path, after)
		}
		// Binary writes of Pkl are refused by the store; the check is before that.
		if c.kind == "application/json" {
			if code := put(store.ContentHash([]byte(before))); code >= 300 {
				t.Fatalf("%s: matching save: %d", c.path, code)
			}
		}
	}
}
