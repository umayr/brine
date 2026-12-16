package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/httpx"
)

func TestLiveUpdatesPageUsesSwitchAndHidableInterval(t *testing.T) {
	router := chi.NewRouter()
	Mount(router, &Handler{engine: "podman"}, httpx.Timeouts{})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/settings/live-updates", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status %d", response.Code)
	}
	body := response.Body.String()
	for _, want := range []string{
		`<h1 class="ui-head-title">Settings</h1>`,
		`<h2 class="ui-section-title">Live updates</h2>`,
		`type="checkbox" class="ui-switch" id="auto-refresh" checked`,
		`id="interval-row"`, `id="refresh-interval"`,
		`<option value="5">5 seconds</option>`, `id="reset-live-updates"`,
		`/static/live-updates.js`,
		`aria-current="page">Live Updates`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("live updates page missing %q", want)
		}
	}
}

func TestWebhooksPageLoadsNoSeparateStylesheet(t *testing.T) {
	router := chi.NewRouter()
	Mount(router, &Handler{engine: "podman"}, httpx.Timeouts{})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/settings/webhooks", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status %d", response.Code)
	}
	body := response.Body.String()
	if strings.Contains(body, "webhooks.css") {
		t.Error("webhooks styles belong in the bundled page CSS")
	}
	for _, want := range []string{`id="hooks-view"`, `id="hooks-tabs"`, `id="hooks-dialog"`, `/static/webhooks.js`} {
		if !strings.Contains(body, want) {
			t.Errorf("webhooks page missing %q", want)
		}
	}
}
