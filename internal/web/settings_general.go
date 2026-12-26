package web

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/switches"
)

type generalSettingsData struct {
	pageData
	BrowserSession bool
	Managed        auth.ManagedFields
	MetricsKey     bool // one is active
	MetricsOn      bool // /metrics is served
	// NetworkRange is nil when the setting is not kept.
	NetworkRange *networkRangeSetting
	// Start is nil without a browser session, and when nothing keeps it.
	Start   *bringStartView
	Factors auth.FactorState

	MetricsSwitch, ConsoleSwitch featureSwitch
}

func (h *settingsPages) settingsGeneral(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var start *bringStartView
	if auth.CookieAuthenticated(r) {
		v := h.bring.bringStartView()
		start = &v
	}
	h.render(w, "settings/general.html", &generalSettingsData{
		NetworkRange:   h.objects.networkRangeSetting(),
		Start:          start,
		pageData:       h.head(r, "settings"),
		BrowserSession: auth.CookieAuthenticated(r),
		Managed:        h.Auth.CredentialFields(),
		MetricsKey:     h.Auth.HasMetricsKey(),
		MetricsOn:      h.metricsOn(),
		Factors:        h.Auth.Factors(),
		MetricsSwitch:  h.switchOf(r, switches.Metrics, h.Metrics),
		ConsoleSwitch:  h.switchOf(r, switches.Console, h.console.local != nil && h.console.local.local),
	})
}

func (h *settingsPages) settingsCredentials(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	reply := func(status int, data any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(data)
	}
	fail := func(status int, message string) { reply(status, map[string]string{"error": message}) }
	if !auth.CookieAuthenticated(r) {
		fail(http.StatusForbidden, "Sign in with a browser session to manage credentials.")
		return
	}

	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		fail(http.StatusUnsupportedMediaType, "Expected a JSON credential change.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var change auth.CredentialChange
	if decoder.Decode(&change) != nil || decoder.Decode(new(any)) != io.EOF {
		fail(http.StatusBadRequest, "Invalid credential change.")
		return
	}
	// A key that reads nothing is not made. Revoking one stays.
	if change.Action == auth.CreateMetricsKey && !h.metricsOn() {
		fail(http.StatusConflict, "/metrics is off, so no key was made. Switch Prometheus metrics on first.")
		return
	}
	result, err := h.Auth.ManageCredentials(r, change)
	if err != nil {
		status := http.StatusServiceUnavailable
		switch {
		case errors.Is(err, auth.ErrCredentialSession), errors.Is(err, auth.ErrCredentialManaged), errors.Is(err, auth.ErrCredentialPassword):
			status = http.StatusForbidden
		case errors.Is(err, auth.ErrCredentialInput), errors.Is(err, auth.ErrCredentialNoChange):
			status = http.StatusBadRequest
		case errors.Is(err, auth.ErrCredentialRate):
			status = http.StatusTooManyRequests
		case errors.Is(err, auth.ErrCredentialChanged):
			status = http.StatusConflict
		}
		fail(status, err.Error())
		return
	}
	if result.SignedOut {
		h.Auth.ClearSessionCookie(w)
	}
	reply(http.StatusOK, result)
}
