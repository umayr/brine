package web

import "net/http"

// settingsAppearance exposes browser-local preferences, not server configuration.
// Rendering this page never queries the engine or evaluates stack source.
func (h *Handler) settingsAppearance(w http.ResponseWriter, r *http.Request) {
	h.render(w, "settings/appearance.html", h.head(r, "settings"))
}

func (h *Handler) settingsLiveUpdates(w http.ResponseWriter, r *http.Request) {
	h.render(w, "settings/live-updates.html", h.head(r, "settings"))
}

func (h *Handler) settingsLogs(w http.ResponseWriter, r *http.Request) {
	h.render(w, "settings/logs.html", h.head(r, "settings"))
}
