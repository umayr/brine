package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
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
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("demo", "a"); err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	Mount(r, nil, st, nil, nil, httpx.Timeouts{}, 0)
	for method, path := range map[string]string{
		http.MethodPost: "/api/stacks",
		http.MethodPut:  "/api/stacks/demo/files/compose.pkl",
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
