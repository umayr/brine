package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/testutil"
)

type registryWebEngine struct {
	engine.Engine
	credentialed, anonymous int
	ref                     string
	credentials             engine.RegistryPullCredentials
}

func (e *registryWebEngine) PullImage(_ context.Context, _ string) (io.ReadCloser, error) {
	e.anonymous++
	return io.NopCloser(strings.NewReader(`{"status":"progress"}`)), nil
}

func (e *registryWebEngine) PullImageWithRegistryCredentials(_ context.Context, ref string, creds engine.RegistryPullCredentials) (io.ReadCloser, error) {
	e.credentialed++
	e.ref, e.credentials = ref, creds
	return io.NopCloser(strings.NewReader(`{"error":"reflect: ` + creds.Password + `"}`)), nil
}

func TestWebRegistryPullRequiresSessionAndCSRFHeader(t *testing.T) {
	t.Parallel()
	const (
		registry = "registry.example.test"
		ref      = registry + "/team/test:v1"
		secret   = "synthetic-pull-marker"
		apiToken = "synthetic-api-only"
	)
	eng := &registryWebEngine{}
	mount := func(noAuth bool) *chi.Mux {
		t.Helper()
		a := testutil.Auth(t, auth.Config{User: "admin", Password: "synthetic-login-only", APIToken: apiToken, NoAuth: noAuth})
		r := chi.NewRouter()
		r.Use(a.Middleware)
		r.Post("/login", a.HandleLogin)
		r.Get("/test/csrf", func(w http.ResponseWriter, r *http.Request) { w.Header().Set("X-Test-CSRF", a.CSRFFor(r)) })
		newHandler(t, Deps{Auth: a, Agent: agent.NewLocalAgent(eng, nil)}).Mount(r)
		return r
	}
	post := func(path string, values url.Values) *http.Request {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r
	}
	router, noAuth := mount(false), mount(true)
	login := httptest.NewRecorder()
	router.ServeHTTP(login, post("/login", url.Values{"user": {"admin"}, "password": {"synthetic-login-only"}}))
	cookies := login.Result().Cookies()
	if login.Code != http.StatusSeeOther || len(cookies) != 1 {
		t.Fatal("login did not issue a browser session")
	}
	lookup := httptest.NewRequest(http.MethodGet, "/test/csrf", nil)
	lookup.AddCookie(cookies[0])
	csrfResponse := httptest.NewRecorder()
	router.ServeHTTP(csrfResponse, lookup)
	csrf := csrfResponse.Header().Get("X-Test-CSRF")
	if csrf == "" {
		t.Fatal("missing test CSRF token")
	}

	for _, tt := range []struct {
		name                                           string
		cookie, bearer, header, formToken, development bool
		alter                                          func(url.Values)
		query                                          string
		wantStatus                                     int
		wantCalls                                      int
	}{
		{name: "anonymous", wantStatus: 401},
		{name: "bearer", bearer: true, header: true, wantStatus: 403},
		{name: "no-auth", development: true, header: true, wantStatus: 403},
		{name: "no CSRF", cookie: true, wantStatus: 403},
		{name: "body CSRF", cookie: true, formToken: true, wantStatus: 403},
		{name: "incomplete", cookie: true, header: true, alter: func(v url.Values) { v.Del("registry_user") }, wantStatus: 200},
		{name: "duplicate", cookie: true, header: true, alter: func(v url.Values) { v.Add("registry_password", secret) }, wantStatus: 200},
		{name: "query credential", cookie: true, header: true, query: "?registry_user=test", wantStatus: 200},
		{name: "valid", cookie: true, header: true, wantStatus: 200, wantCalls: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			eng.credentialed, eng.anonymous = 0, 0
			values := url.Values{"ref": {ref}, "registry": {registry}, "registry_user": {"fixture"}, "registry_password": {secret}}
			if tt.alter != nil {
				tt.alter(values)
			}
			if tt.formToken {
				values.Set("_csrf", csrf)
			}
			r := post("/web/images/pull"+tt.query, values)
			if tt.cookie {
				r.AddCookie(cookies[0])
			}
			if tt.bearer {
				r.Header.Set("Authorization", "Bearer "+apiToken)
			}
			if tt.header {
				r.Header.Set("X-CSRF-Token", csrf)
			}
			w := httptest.NewRecorder()
			if tt.development {
				noAuth.ServeHTTP(w, r)
			} else {
				router.ServeHTTP(w, r)
			}
			if w.Code != tt.wantStatus || eng.credentialed != tt.wantCalls || eng.anonymous != 0 || strings.Contains(w.Body.String(), secret) {
				t.Fatalf("status=%d credentialed=%d anonymous=%d; expected status=%d credentialed=%d and no reflection", w.Code, eng.credentialed, eng.anonymous, tt.wantStatus, tt.wantCalls)
			}
			if tt.wantCalls != 0 && (eng.ref != ref || eng.credentials.Registry != registry || eng.credentials.Username != "fixture" || eng.credentials.Password != secret || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), "engine reported an image pull error")) {
				t.Fatal("authorized request did not pass the credential once or report a sanitized error")
			}
		})
	}
}

// An engine that cannot pull with credentials, such as another host's, must not
// be offered them. The lifecycle guard around it claims that it can.
func TestImagesPageAsksForCredentialsOnlyWhereTheyWork(t *testing.T) {
	t.Parallel()
	a := testutil.Auth(t, auth.Config{User: "admin", Password: "synthetic-login-only", APIToken: "synthetic-api-only"})
	for _, c := range []struct {
		engine engine.Engine
		want   bool
	}{{&registryWebEngine{}, true}, {struct{ engine.Engine }{}, false}} {
		r := chi.NewRouter()
		r.Use(a.Middleware)
		r.Post("/login", a.HandleLogin)
		newHandler(t, Deps{Agent: agent.NewLocalAgent(c.engine, nil), Engine: "docker", Auth: a, DeployTimeout: time.Second, Timeouts: httpx.Timeouts{Default: time.Second, Lifecycle: time.Second}}).Mount(r)
		login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("user=admin&password=synthetic-login-only"))
		login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		signedIn := httptest.NewRecorder()
		r.ServeHTTP(signedIn, login)
		page := httptest.NewRequest(http.MethodGet, "/resources/images", nil)
		for _, cookie := range signedIn.Result().Cookies() {
			page.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, page)
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `name="registry_password"`) != c.want {
			t.Errorf("%T: status %d, want the fields %v", c.engine, w.Code, c.want)
		}
	}
}
