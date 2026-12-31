package server

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/switches"
	"github.com/umayr/brine/internal/testutil"
)

func TestAllRegisteredRoutesAreGuarded(t *testing.T) {
	t.Parallel()
	a := testutil.Auth(t, auth.Config{User: "admin", Password: "synthetic-password"})
	s := newServer(t, Deps{Auth: a})
	testutil.OK(t, s.switches.Turn(switches.CloneWithGit, true))
	login := httptest.NewRequest("POST", "/login", strings.NewReader("user=admin&password=synthetic-password"))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	s.router.ServeHTTP(response, login)
	cookies := response.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("login failed")
	}
	params := regexp.MustCompile(`\{[^}]+\}`)
	count := 0
	err := chi.Walk(s.mux, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if route == "/login" || route == "/login/factor" || route == "/api/health" || strings.HasPrefix(route, "/static/") {
			return nil
		}
		path := params.ReplaceAllString(route, "example")
		path = strings.ReplaceAll(path, "*", "example")
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		wantAnonymous, wantWithoutCSRF := http.StatusUnauthorized, http.StatusForbidden
		if strings.HasPrefix(route, "/git/") {
			wantWithoutCSRF = http.StatusUnauthorized // a session is no login there
		}
		if w.Code != wantAnonymous {
			t.Errorf("unauthenticated %s %s: got %d, want %d", method, route, w.Code, wantAnonymous)
		}
		if method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch || method == http.MethodDelete {
			r = httptest.NewRequest(method, path, nil)
			r.AddCookie(cookies[0])
			w = httptest.NewRecorder()
			s.router.ServeHTTP(w, r)
			if w.Code != wantWithoutCSRF {
				t.Errorf("missing CSRF %s %s: got %d, want %d", method, route, w.Code, wantWithoutCSRF)
			}
		}
		count++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if count < 50 {
		t.Fatalf("unexpected route count: %d", count)
	}
}

func TestCookieMutationsRequireCSRF(t *testing.T) {
	t.Parallel()
	a := testutil.Auth(t, auth.Config{User: "admin", Password: "synthetic-password"})
	s := newServer(t, Deps{Auth: a})
	login := httptest.NewRequest("POST", "/login", strings.NewReader("user=admin&password=synthetic-password"))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	s.router.ServeHTTP(response, login)
	cookies := response.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("login failed")
	}
	for _, path := range []string{"/api/stacks", "/web/stacks/local/example/up", "/api/images/pull"} {
		r := httptest.NewRequest("POST", path, nil)
		r.AddCookie(cookies[0])
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: got %d", path, w.Code)
		}
	}
}

func TestProtectedRoutesRejectUnauthenticated(t *testing.T) {
	t.Parallel()
	a := testutil.Auth(t, auth.Config{User: "admin", Password: "synthetic-password", APIToken: "synthetic-token"})
	s := newServer(t, Deps{Auth: a})
	for _, tc := range []struct{ method, path string }{
		{"POST", "/api/stacks"}, {"DELETE", "/api/stacks/local/example"}, {"POST", "/web/stacks/local/example/up"},
		{"GET", "/api/containers/example/logs"}, {"GET", "/web/containers/example/logs"}, {"POST", "/api/images/pull"},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: %d", tc.method, tc.path, w.Code)
		}
		if strings.Contains(w.Body.String(), "synthetic-") {
			t.Error("credential leaked")
		}
	}
}

func TestGitCreationRoutesRequireAuthAndCSRF(t *testing.T) {
	t.Parallel()
	a := testutil.Auth(t, auth.Config{User: "admin", Password: "synthetic-password"})
	s := newServer(t, Deps{Auth: a})
	login := httptest.NewRequest("POST", "/login", strings.NewReader("user=admin&password=synthetic-password"))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	lw := httptest.NewRecorder()
	s.router.ServeHTTP(lw, login)
	cookies := lw.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("login failed")
	}
	for _, path := range []string{"/api/stacks/git", "/web/stacks/git"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest("POST", path, nil)
			req.Header.Set("Accept", "application/json")
			w := httptest.NewRecorder()
			s.router.ServeHTTP(w, req)
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("unauthenticated status %d", w.Code)
			}
			req = httptest.NewRequest("POST", path, nil)
			req.AddCookie(cookies[0])
			w = httptest.NewRecorder()
			s.router.ServeHTTP(w, req)
			if w.Code != http.StatusForbidden {
				t.Fatalf("missing CSRF status %d", w.Code)
			}
		})
	}
}
