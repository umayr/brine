package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// unreadableDemo is a store whose stack "demo" has a file that cannot be read.
func unreadableDemo(t *testing.T, stack *store.Stack) *store.FSStore {
	st := testutil.Stacks(t, filepath.Join(t.TempDir(), "private diagnostic"), stack)
	if stack.Git == nil {
		testutil.Unreadable(t, st, "demo", "compose.pkl")
	}
	return st
}

func TestStackReadDistinguishesMissingFromUnavailableMetadata(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "")
	stack, err := st.Create("unavailable", "// synthetic\n")
	if err != nil {
		t.Fatal(err)
	}
	// An unusable stored Git folder produces a private diagnostic in the store.
	meta := []byte(`{"git":{"folder":"/SYNTHETIC_PRIVATE_WORKSPACE"}}`)
	testutil.OK(t, os.WriteFile(filepath.Join(filepath.Dir(stack.PklPath), "meta.json"), meta, 0600))
	const token = "synthetic-api-token"
	a := testutil.Auth(t, auth.Config{User: "test", Password: "synthetic-password", APIToken: token})
	r := chi.NewRouter()
	r.Use(a.Middleware)
	mount(t, r, Deps{Stacks: st})
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"missing", `{"error":"stack not found"}`, http.StatusNotFound},
		{"invalid.name", `{"error":"stack not found"}`, http.StatusNotFound},
		{"unavailable", `{"error":"stack metadata unavailable; check local stack storage"}`, http.StatusInternalServerError},
	} {
		for _, route := range []struct{ method, suffix string }{
			{http.MethodGet, ""},
			{http.MethodPost, "/up"},
			{http.MethodPost, "/down"},
			{http.MethodGet, "/plan"},
			{http.MethodGet, "/validate"},
		} {
			t.Run(tc.name+route.suffix, func(t *testing.T) {
				path := "/api/stacks/local/" + tc.name + route.suffix
				req := httptest.NewRequest(route.method, path, nil)
				req.Header.Set("Accept", "application/json")
				w := httptest.NewRecorder()
				r.ServeHTTP(w, req)
				if w.Code != http.StatusUnauthorized {
					t.Fatalf("unauthenticated status = %d, want 401", w.Code)
				}
				req = httptest.NewRequest(route.method, path, nil)
				req.Header.Set("Authorization", "Bearer "+token)
				w = httptest.NewRecorder()
				r.ServeHTTP(w, req)
				if w.Code != tc.status || strings.TrimSpace(w.Body.String()) != tc.body {
					t.Errorf("status = %d, want %d; response must contain only the expected safe diagnostic", w.Code, tc.status)
				}
			})
		}
	}
}

// A stack whose configuration cannot be read is never operated on, and the
// refusal carries no private diagnostic. Lifecycle routes no longer read the
// configuration here; with Brine's own agent off they are refused outright.
func TestStackLifecycleRefusalRedactsConfigurationReadFailure(t *testing.T) {
	t.Parallel()
	for _, route := range []struct{ method, suffix string }{
		{http.MethodPost, "/up"},
		{http.MethodGet, "/plan"},
	} {
		t.Run(route.suffix, func(t *testing.T) {
			runner := dill.New()
			runner.CheckSource = func(string) error {
				t.Error("Dill reached despite the refusal")
				return errors.New("synthetic source guard")
			}
			r := chi.NewRouter()
			mount(t, r, Deps{LocalOff: "Brine's own agent did not start", Agent: agent.NewLocalAgent(nil, runner), Stacks: unreadableDemo(t, &store.Stack{ID: "demo", Name: "demo"}), DeployTimeout: time.Second})
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(route.method, "/api/stacks/local/demo"+route.suffix, nil))
			if w.Code != http.StatusServiceUnavailable || w.Header().Get("Content-Type") != "application/json" || !strings.Contains(w.Body.String(), `"code":"local_deploys_off"`) || strings.Contains(w.Body.String(), "private diagnostic") {
				t.Errorf("response = %d %q, want 503 local_deploys_off", w.Code, w.Body.String())
			}
		})
	}
}

func TestStackReadAndUpdateErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		method, body string
		stack        store.Stack
		status       int
	}{
		{"GET", "", store.Stack{ID: "demo", Name: "demo"}, http.StatusInternalServerError},
		{"PUT", `{"pkl_content":"x"}`, store.Stack{ID: "other", Name: "other"}, http.StatusNotFound},
		{"PUT", `{"pkl_content":"x"}`, store.Stack{ID: "demo", Name: "demo", Git: &store.GitSource{ReadOnly: true}}, http.StatusForbidden},
		{"PUT", `{"pkl_content":"x"}`, store.Stack{ID: "demo", Name: "demo"}, http.StatusInternalServerError},
	} {
		r := chi.NewRouter()
		st := testutil.Stacks(t, "", &tc.stack)
		if tc.stack.Name == "demo" {
			st = unreadableDemo(t, &tc.stack)
		}
		mount(t, r, Deps{Stacks: st, DeployTimeout: time.Second})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(tc.method, "/api/stacks/local/demo", strings.NewReader(tc.body)))
		if w.Code != tc.status || strings.Contains(w.Body.String(), "private diagnostic") {
			t.Fatalf("%s: %d %s", tc.method, w.Code, w.Body.String())
		}
	}
}
