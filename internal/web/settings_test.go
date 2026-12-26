package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/testutil"
)

func TestAppearanceSettingsRoute(t *testing.T) {
	t.Parallel()
	// Nil engine/store dependencies are deliberate: settings must be usable
	// without contacting an engine, reading stacks, or evaluating source.
	h := newHandler(t, Deps{Engine: "podman"})
	router := chi.NewRouter()
	h.Mount(router)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/settings", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("settings status: %d, body: %s", response.Code, response.Body.String())
	}
	body := response.Body.String()
	for _, want := range []string{
		"Appearance — Brine", `<h1 class="ui-head-title">Appearance</h1>`, "podman",
		`href="/settings" aria-current="page"`,
		`data-pref="theme:dark"`, `data-pref="density:compact"`, `class="ui-seg"`,
		`data-reset-appearance`, `role="status"`,
		`class="ui-section-title">Preview</h2>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("settings missing %q", want)
		}
	}
	if got := strings.Count(body, `name="brine-accent"`); got != 6 {
		t.Errorf("accent options: got %d, want 6", got)
	}
	if strings.Contains(body, "template error") {
		t.Fatal("settings render contained a template error")
	}

	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/settings", nil))
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("settings must not introduce a server write endpoint: %d", response.Code)
	}
}

func TestAppearanceSettingsRequiresAuthentication(t *testing.T) {
	t.Parallel()
	authn := testutil.Auth(t, auth.Config{User: "admin", Password: "test-only-password"})
	router := chi.NewRouter()
	router.Use(authn.Middleware)
	newHandler(t, Deps{Auth: authn}).Mount(router)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/settings", nil))
	if response.Code != http.StatusFound || !strings.HasPrefix(response.Header().Get("Location"), "/login?") {
		t.Fatalf("unauthenticated settings: status %d, location %q", response.Code, response.Header().Get("Location"))
	}
	if strings.Contains(response.Body.String(), `data-pref="theme:dark"`) {
		t.Fatal("settings leaked through the auth guard")
	}
}
