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

func (h *secretPages) secretSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	d := secretSettingsData{pageData: h.head(r, "settings")}
	if h.Secrets.Providers != nil {
		d.Available, d.Connections = true, h.Secrets.Providers.ManagedConnections()
	}
	h.render(w, "settings/secrets.html", &d)
}
