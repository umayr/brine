package web

import "net/http"

// settingsAppearance exposes browser-local preferences, not server configuration.
// Rendering this page never queries the engine or evaluates stack source.
func (h *Handler) settingsAppearance(w http.ResponseWriter, r *http.Request) {
	h.render(w, r, "settings/appearance.html", &pageData{Page: "settings"})
}

func (h *Handler) settingsLiveUpdates(w http.ResponseWriter, r *http.Request) {
	h.render(w, r, "settings/live-updates.html", &pageData{Page: "settings"})
}

func (h *Handler) settingsLogs(w http.ResponseWriter, r *http.Request) {
	h.render(w, r, "settings/logs.html", &pageData{Page: "settings"})
}
