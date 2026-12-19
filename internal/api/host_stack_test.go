package api

import (
	"context"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
)

// A stack that deploys to a host is never operated on this machine instead.
func TestHostStackIsNeverRunLocally(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("demo", "x"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHost("demo", "h1"); err != nil {
		t.Fatal(err)
	}
	h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, dill.New("unused")), deployTimeout: time.Second}
	request := func(body string) *httptest.ResponseRecorder {
		route := chi.NewRouteContext()
		route.URLParam("name")
		route.URLParams.Add("name", "demo")
		r := httptest.NewRequest("POST", "/", strings.NewReader(body)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		switch body {
		case "teardown":
			r = httptest.NewRequest("POST", "/", strings.NewReader(`{"confirm":"demo"}`)).WithContext(r.Context())
			h.teardown(w, r)
		case "delete":
			r = httptest.NewRequest("DELETE", "/", strings.NewReader(`{"remove_containers":true}`)).WithContext(r.Context())
			h.delete(w, r)
		case "delete-keep":
			r = httptest.NewRequest("DELETE", "/", strings.NewReader(`{"remove_containers":false}`)).WithContext(r.Context())
			h.delete(w, r)
		case "plan":
			h.plan(w, r)
		default:
			h.lifecycle(w, r, body, false, func(context.Context, string, io.Writer) error {
				t.Errorf("%s ran on this machine", body)
				return nil
			})
		}
		return w
	}
	for _, action := range []string{"up", "down", "stop", "start", "restart", "teardown", "delete", "delete-keep", "plan"} {
		if w := request(action); w.Code != 409 || !strings.Contains(w.Body.String(), "Nothing was run on this machine") {
			t.Errorf("%s: %d %s", action, w.Code, w.Body.String())
		}
	}
	if _, err := st.Get("demo"); err != nil {
		t.Fatalf("the stack was deleted: %v", err)
	}
}

// Git auto-deploy is paused, so a host stack cannot have it. The refusal says why.
func TestHostStackRefusesGitAutoDeployWithAReason(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, _ := st.RepoDir("g")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateFromGit("g", &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHost("g", "h1"); err != nil {
		t.Fatal(err)
	}
	h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, dill.New("unused")), deployTimeout: time.Second}
	route := chi.NewRouteContext()
	route.URLParams.Add("name", "g")
	r := httptest.NewRequest("PATCH", "/", strings.NewReader(`{"auto_deploy":true}`)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
	w := httptest.NewRecorder()
	h.gitUpdateSource(w, r)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "not available for host stacks") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}
