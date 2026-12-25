//go:build unix

package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

func TestGitPushOptionsRejectInvalidBodiesWithoutInvokingGit(t *testing.T) {
	router, calls := newGitPushOptionsRouter(t, false)
	for _, tc := range []struct{ name, body string }{
		{"truncated", "{"},
		{"null body", "null"},
		{"array", "[]"},
		{"null message", `{"message":null}`},
		{"wrong type", `{"message":false}`},
		{"invalid UTF-8", "{\"message\":\"\xff\"}"},
		{"unknown option", `{"unknown":"text"}`},
		{"wrong case", `{"Message":"text"}`},
		{"wrong token type", `{"token":1}`},
		{"duplicate token", `{"token":"a","token":"b"}`},
		{"extra option", `{"message":"text","unknown":"value"}`},
		{"duplicate option", `{"message":"first","message":"second"}`},
		{"escaped duplicate", `{"message":"first","\u006dessage":"second"}`},
		{"second value", `{} {}`},
		{"trailing garbage", `{} trailing`},
		{"oversized message", `{"message":"` + strings.Repeat("a", maxGitPushOptionsBytes) + `"}`},
		{"oversized trailing whitespace", "{}" + strings.Repeat(" ", maxGitPushOptionsBytes)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := postGitPushOptions(router, tc.body, true)
			if w.Code != http.StatusBadRequest || strings.TrimSpace(w.Body.String()) != `{"error":"invalid request body"}` {
				t.Errorf("response = %d %q, want generic 400", w.Code, w.Body.String())
			}
			assertGitPushNotInvoked(t, calls)
		})
	}
}

func TestGitPushOptionsPreserveAuthorizationAndDefaults(t *testing.T) {
	const defaultMessage = "chore: update stack via brine"
	for _, tc := range []struct {
		name, body       string
		readOnly, authed bool
		status           int
	}{
		{"no body", "", false, true, http.StatusBadRequest},
		{"no token", `{"message":"text"}`, false, true, http.StatusBadRequest},
		{"read-only", "{", true, true, http.StatusForbidden},
		{"unauthenticated", "{", false, false, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router, calls := newGitPushOptionsRouter(t, tc.readOnly)
			w := postGitPushOptions(router, tc.body, tc.authed)
			if w.Code != tc.status {
				t.Errorf("response status = %d, want %d", w.Code, tc.status)
			}
			assertGitPushNotInvoked(t, calls)
		})
	}

	// The token GET returns, and only it, pushes what it listed.
	root := t.TempDir()
	st, err := store.NewFSStore(root)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := st.RepoDir("demo")
	if err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(t.TempDir(), "remote.git")
	run := func(args ...string) string {
		out, err := exec.Command("git", args...).Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return string(out)
	}
	run("init", "--quiet", "--bare", "-b", "main", remote)
	run("init", "--quiet", "-b", "main", dir)
	compose := filepath.Join(dir, "compose.pkl")
	if err := os.WriteFile(compose, []byte("// one\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run("-C", dir, "add", ".")
	run("-C", dir, "-c", "user.name=t", "-c", "user.email=t@localhost", "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "seed")
	run("-C", dir, "remote", "add", "origin", remote)
	run("-C", dir, "push", "--quiet", "origin", "main")
	if _, err := st.CreateFromGit("demo", &store.GitSource{URL: remote, Branch: "main"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	// One file the editor made, and one it did not.
	if err := st.WriteFile("demo", "extra.pkl", "// extra\n"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stray.pkl"), []byte("// stray\n"), 0600); err != nil {
		t.Fatal(err)
	}
	router := gitPushRouter(t, st, git.New())

	req := httptest.NewRequest(http.MethodGet, "/api/stacks/demo/git/push", nil)
	req.Header.Set("Authorization", "Bearer "+gitPushTestToken)
	got := httptest.NewRecorder()
	router.ServeHTTP(got, req)
	var review struct {
		Token string
		Files []git.Change
	}
	if err := json.Unmarshal(got.Body.Bytes(), &review); err != nil || len(review.Files) != 1 || review.Files[0] != (git.Change{Status: "new", Path: "extra.pkl"}) {
		t.Fatalf("review = %d %s", got.Code, got.Body.String())
	}
	if w := postGitPushOptions(router, `{"token":"stale"}`, true); !strings.Contains(w.Body.String(), "[brine:error]") {
		t.Fatalf("stale token = %s", w.Body.String())
	}
	if w := postGitPushOptions(router, `{"token":"`+review.Token+`"}`, true); !strings.Contains(w.Body.String(), "[brine:done]") {
		t.Fatalf("push = %s", w.Body.String())
	}
	if subject := run("-C", remote, "log", "-1", "--pretty=%s", "main"); strings.TrimSpace(subject) != defaultMessage {
		t.Fatalf("subject = %q", subject)
	}
}

const gitPushTestToken = "synthetic-api-token"

func newGitPushOptionsRouter(t *testing.T, readOnly bool) (*chi.Mux, string) {
	t.Helper()
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir, err := st.RepoDir("demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.pkl"), []byte("// synthetic\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateFromGit("demo", &store.GitSource{URL: "synthetic.invalid", ReadOnly: readOnly}, ""); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "git-recorder")
	// The fake records every invocation in its cwd and never executes Git.
	const script = `#!/bin/sh
while [ "$1" = "-c" ]; do shift 2; done
printf '%s\n' "$1" >> calls
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return gitPushRouter(t, st, &git.Runner{Binary: bin}), filepath.Join(dir, "calls")
}

func gitPushRouter(t *testing.T, st *store.FSStore, runner *git.Runner) *chi.Mux {
	t.Helper()
	a, err := auth.New(auth.Config{User: "test", Password: "synthetic-password", APIToken: gitPushTestToken})
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.Use(a.Middleware)
	mount(t, router, Deps{Stacks: st, Git: runner, Timeouts: httpx.Timeouts{Default: time.Minute, Lifecycle: time.Minute}, DeployTimeout: time.Minute})
	return router
}

func postGitPushOptions(router *chi.Mux, body string, authed bool) *httptest.ResponseRecorder {
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(http.MethodPost, "/api/stacks/demo/git/push", nil)
	} else {
		r = httptest.NewRequest(http.MethodPost, "/api/stacks/demo/git/push", strings.NewReader(body))
	}
	if authed {
		r.Header.Set("Authorization", "Bearer "+gitPushTestToken)
	}
	w := &deadlineRecorder{httptest.NewRecorder()}
	router.ServeHTTP(w, r)
	return w.ResponseRecorder
}

func assertGitPushNotInvoked(t *testing.T, calls string) {
	t.Helper()
	if _, err := os.Stat(calls); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("unexpected synthetic Git invocation or stat error: %v", err)
	}
}
