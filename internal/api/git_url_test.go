package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// No answer about a stack carries the user or password of its Git URL, and the
// stored URL keeps them.
func TestGitURLCredentialsAreNeverReturned(t *testing.T) {
	t.Parallel()
	const stored = "https://synthetic-user:synthetic-secret@example.invalid/repo.git"
	st := testutil.Stacks(t, "")
	dir := testutil.Repo(t, st, "demo")
	testutil.Write(t, filepath.Join(dir, "compose.pkl"), "x")
	if _, err := st.CreateFromGit("demo", "", "demo", &store.GitSource{URL: stored, Branch: "main"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	testutil.OK(t, st.UpdateGitStatus("demo", "", "fatal: unable to access '"+stored+"'", time.Now()))
	h := &stackHandler{whole(t, Deps{Stacks: st})}
	call := func(name string, handle http.HandlerFunc, method, body string) {
		t.Helper()
		route := chi.NewRouteContext()
		route.URLParams.Add("host", "local")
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
