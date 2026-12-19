package web

import (
	"net/http"

	"github.com/umayr/brine/internal/secretproviders"
)

type secretSettingsData struct {
	pageData
	Available   bool
	Connections []secretproviders.Connection
}

func (h *Handler) secretSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	d := secretSettingsData{pageData: pageData{Page: "settings"}}
	if h.secrets != nil && h.secrets.Providers != nil {
		d.Available, d.Connections = true, h.secrets.Providers.ManagedConnections()
	}
	h.render(w, r, "settings/secrets.html", &d)
}
