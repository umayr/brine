package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

func TestAuthenticatedAppearanceAndPublicAssets(t *testing.T) {
	t.Parallel()
	authn := testutil.Auth(t, auth.Config{User: "admin", Password: "test-only-password"})
	router := chi.NewRouter()
	router.Use(authn.Middleware)
	newHandler(t, Deps{Auth: authn, Engine: "podman"}).Mount(router)

	// Login styling must work before a session exists. Exercise the embedded
	// files through the real static route and auth middleware, not disk reads.
	for _, path := range []string{
		"/static/theme.js", "/static/theme.css", "/static/ui.js",
		"/static/vendor/brine.css", "/static/vendor/editor.js",
		"/static/fonts/IBMPlexMono-Regular.woff2", "/static/fonts/IBMPlexMono-Medium.woff2",
		"/static/fonts/IBMPlexMono-SemiBold.woff2", "/static/fonts/OFL.txt",
		"/static/icons/chevron-down.svg", "/static/icons/circle-check.svg", "/static/icons/circle-x.svg",
		"/static/icons/circle-help.svg", "/static/icons/circle-minus.svg",
		"/static/icons/clock-3.svg", "/static/icons/info.svg",
		"/static/icons/loader-circle.svg", "/static/icons/circle-play.svg", "/static/icons/triangle-alert.svg", "/static/icons/LICENSE",
	} {
		t.Run(path, func(t *testing.T) {
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
			if response.Code != http.StatusOK || response.Body.Len() == 0 {
				t.Fatalf("public asset: status %d, bytes %d", response.Code, response.Body.Len())
			}
			if strings.HasSuffix(path, ".woff2") && (response.Header().Get("Content-Type") != "font/woff2" || !strings.HasPrefix(response.Body.String(), "wOF2")) {
				t.Fatalf("font served as %q", response.Header().Get("Content-Type"))
			}
		})
	}

	form := url.Values{"user": {"admin"}, "password": {"test-only-password"}, "next": {"/settings"}}
	request := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	login := httptest.NewRecorder()
	authn.HandleLogin(login, request)
	if login.Code != http.StatusSeeOther || login.Header().Get("Location") != "/settings" {
		t.Fatalf("login: %d, location %q", login.Code, login.Header().Get("Location"))
	}
	request = httptest.NewRequest(http.MethodGet, "/settings", nil)
	for _, cookie := range login.Result().Cookies() {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	body := response.Body.String()
	if response.Code != http.StatusOK || strings.Contains(body, "template error") {
		t.Fatalf("authenticated settings: %d, body %s", response.Code, body)
	}
	for _, want := range []string{`action="/logout"`, `name="_csrf" value="`, "admin", `aria-current="page"`, "podman"} {
		if !strings.Contains(body, want) {
			t.Errorf("authenticated settings missing %q", want)
		}
	}
	if strings.Contains(body, `name="_csrf" value=""`) || strings.Contains(body, "test-only-password") {
		t.Error("settings must include CSRF protection, not credentials")
	}
}

// dashboardEngine has no images to list: the Dashboard asks for none.
type dashboardEngine struct {
	engine.Engine
	containers   []engine.ContainerInfo
	containerErr error
}

func (e dashboardEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	return e.containers, e.containerErr
}

func TestDashboardAvailability(t *testing.T) {
	t.Parallel()
	unavailable := errors.New("private backend connection detail")
	for _, tc := range []struct {
		name            string
		stacksFail      bool
		containerErr    error
		populated       bool
		want, notWanted []string
	}{
		{
			name:      "empty is not unavailable",
			want:      []string{"No stacks yet", "0 of 0 containers run.", "data-stack-empty"},
			notWanted: []string{"Inventory unavailable", "needs you", "could not be read", "engine unavailable"},
		},
		{
			name: "a stopped stack is shown as stopped, not as an alert", populated: true,
			want:      []string{`data-level="off"`, ">stopped<", `href="/stacks/local/example-stack"`, "0 of 1 container runs."},
			notWanted: []string{"Inventory unavailable", "needs you", "data-attention=\"err", "data-attention=\"warn", "No stacks yet"},
		},
		{
			name: "stack failure is independent", stacksFail: true,
			want:      []string{"Stacks could not be read", `aria-label="Open: Stacks Inventory unavailable"`, "0 of 0 containers run."},
			notWanted: []string{"All fine", "No stacks yet", "data-stack-empty", "containers could not be read"},
		},
		{
			name: "container failure is independent", containerErr: unavailable,
			want:      []string{"Containers could not be read", `aria-label="Open: Containers Inventory unavailable"`, "engine unavailable"},
			notWanted: []string{"All fine", "containers run.", "Stacks could not be read", "ui-mark-ok"},
		},
		{
			name: "all unavailable", stacksFail: true, containerErr: unavailable,
			want:      []string{"Stacks could not be read", "containers could not be read.", `aria-label="Open: Stacks Inventory unavailable"`, `aria-label="Open: Containers Inventory unavailable"`},
			notWanted: []string{"All fine", "No stacks yet", "data-stack-empty", "0 of 0"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := testutil.Stacks(t, "")
			eng := dashboardEngine{containerErr: tc.containerErr}
			if tc.populated {
				st = testutil.Stacks(t, "", &store.Stack{ID: "example-stack", Name: "example-stack"})
				eng.containers = []engine.ContainerInfo{{ID: "stopped-id", Name: "stopped-container", State: "exited", Status: "Exited (0) 2 hours ago", Stack: "example-stack"}}
			}
			if tc.stacksFail {
				testutil.Unlisted(t, st)
			}
			h := newHandler(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(eng, nil)})
			response := httptest.NewRecorder()
			h.home.dashboardBody(response, httptest.NewRequest(http.MethodGet, "/web/dashboard", nil))
			body := response.Body.String()
			if response.Code != http.StatusOK || strings.Contains(body, "template error") {
				t.Fatalf("dashboard: %d, body %s", response.Code, body)
			}
			for _, want := range tc.want {
				if !strings.Contains(body, want) {
					t.Errorf("missing %q", want)
				}
			}
			for _, unwanted := range append(tc.notWanted, unavailable.Error(), "available locally") {
				if strings.Contains(body, unwanted) {
					t.Errorf("unexpected %q", unwanted)
				}
			}
		})
	}
}

func TestBuildingBlocksEscapeMetadata(t *testing.T) {
	t.Parallel()
	rs := testutil.Recipes(t, "")
	if _, err := rs.Create(`A "quoted" <img src=x onerror=alert(1)>`, `<script>alert(2)</script>`, `<svg onload=alert(3)>`, "// body"); err != nil {
		t.Fatal(err)
	}
	h := newHandler(t, Deps{Recipes: rs})
	response := httptest.NewRecorder()
	h.catalog.recipeList(response, httptest.NewRequest(http.MethodGet, "/recipes", nil))
	body := response.Body.String()
	if response.Code != http.StatusOK || !strings.Contains(body, "ui-button") {
		t.Fatalf("building blocks: %d, body %s", response.Code, body)
	}
	for _, raw := range []string{"<img", "<script>alert", "<svg onload", `data-name="A "`} {
		if strings.Contains(body, raw) {
			t.Errorf("unsafe page contains %q", raw)
		}
	}
	for _, escaped := range []string{"&lt;img", "&lt;script", "&lt;svg", "&#34;quoted&#34;"} {
		if !strings.Contains(body, escaped) {
			t.Errorf("page missing escaped value %q", escaped)
		}
	}
}
