package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/store"
)

// No answer about a stack carries the user or password of its Git URL, and the
// stored URL keeps them.
func TestGitURLCredentialsAreNeverReturned(t *testing.T) {
	const stored = "https://synthetic-user:synthetic-secret@example.invalid/repo.git"
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir, err := st.RepoDir("demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.pkl"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateFromGit("demo", &store.GitSource{URL: stored, Branch: "main"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateGitStatus("demo", "", "fatal: unable to access '"+stored+"'", time.Now()); err != nil {
		t.Fatal(err)
	}
	h := &stackHandler{whole(t, Deps{Stacks: st})}
	call := func(name string, handle http.HandlerFunc, method, body string) {
		t.Helper()
		route := chi.NewRouteContext()
		route.URLParams.Add("name", "demo")
		req := httptest.NewRequest(method, "/", strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		handle(w, req)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "https://example.invalid/repo.git") || strings.Contains(w.Body.String(), "synthetic-") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	call("list", h.list, "GET", "")
	call("get", h.get, "GET", "")
	call("git status", h.gitInfo, "GET", "")
	call("git settings", h.gitUpdateSource, "PATCH", `{"poll_interval":"10m"}`)
	got, err := st.Get("demo")
	if err != nil || got.Git.URL != stored {
		t.Fatalf("the stored URL changed: %v %v", got, err)
	}
}
