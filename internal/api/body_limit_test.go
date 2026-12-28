package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/testutil"
)

type endless struct{}

func (endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'a'
	}
	return len(p), nil
}

// A body is not read without end into memory.
func TestAPIRefusesAnEndlessBody(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "demo", "a")
	r := chi.NewRouter()
	mount(t, r, Deps{Stacks: st})
	for method, path := range map[string]string{
		http.MethodPost: "/api/stacks",
		http.MethodPut:  "/api/stacks/local/demo/files/compose.pkl",
	} {
		read := &io.LimitedReader{R: endless{}, N: 1 << 30}
		req := httptest.NewRequest(method, path, io.MultiReader(strings.NewReader(`{"content":"`), read))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest || read.N < 1<<30-2*maxJSONBody {
			t.Fatalf("%s: %d after %d bytes", path, w.Code, 1<<30-read.N)
		}
	}
}
