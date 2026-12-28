package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

func TestGitPullFailurePreservesLastCommit(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "")
	dir := testutil.Repo(t, st, "test")
	testutil.Write(t, filepath.Join(dir, "compose.pkl"), "x")
	if _, err := st.CreateFromGit("test", "", "test", &store.GitSource{URL: "example"}, ""); err != nil {
		t.Fatal(err)
	}
	testutil.OK(t, st.UpdateGitStatus("test", "previous", "", time.Now()))
	req := httptest.NewRequest("POST", "/", nil)
	route := chi.NewRouteContext()
	route.URLParams.Add("host", "local")
	route.URLParams.Add("name", "test")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, route))
	w := httptest.NewRecorder()
	(newHandler(t, Deps{Stacks: st, Git: git.New(), DeployTimeout: time.Second})).editor.stackGitPull(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	got, err := st.Get("test")
	if err != nil {
		t.Fatal(err)
	}
	if got.Git.LastCommit != "previous" || !strings.Contains(got.Git.SyncError, "check working tree") {
		t.Fatalf("status = %+v", got.Git)
	}
}
