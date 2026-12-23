package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

func TestAPIListsAndDeletesAnUnreadableStack(t *testing.T) {
	root := t.TempDir()
	st, err := store.NewFSStore(root)
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(root, "stacks", "half")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	Mount(r, nil, st, nil, nil, httpx.Timeouts{}, 0)
	do := func(method, path, body string) (int, string) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w.Code, w.Body.String()
	}
	if code, body := do(http.MethodGet, "/api/stacks", ""); code != 200 || !strings.Contains(body, `{"name":"half","unreadable":true}`) {
		t.Fatalf("list: %d %s", code, body)
	}
	for _, refused := range []string{"", `{"confirm":"other"}`, `{"confirm":"half","remove_containers":true}`, `{"confirm":"half","forget":true}`} {
		if code, body := do(http.MethodDelete, "/api/stacks/half", refused); code < 400 {
			t.Fatalf("%q: %d %s", refused, code, body)
		}
		if _, err := os.Stat(folder); err != nil {
			t.Fatalf("%q deleted the folder", refused)
		}
	}
	if code, body := do(http.MethodDelete, "/api/stacks/half", `{"confirm":"half"}`); code != 204 {
		t.Fatalf("delete: %d %s", code, body)
	}
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Fatal("still there", err)
	}
}
