package web

import (
	"net/http"

	"github.com/umayr/brine/internal/auth"
)

type metricsHistorySettingsData struct {
	pageData
	On        bool
	Recording bool
	Reason    string
	Path      string
	Size      string
	SizeKnown bool
}

// settingsMetricsHistory says whether metrics history records, where its file
// is and how big it is. It changes only at restart, so the page has no form.
func (h *Handler) settingsMetricsHistory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !auth.IsOwner(r) {
		http.Error(w, "Only the owner can open this page", http.StatusForbidden)
		return
	}
	data := &metricsHistorySettingsData{pageData: pageData{Page: "settings"}}
	if h.metricsHistory != nil {
		st := h.metricsHistory.Status()
		data.On, data.Recording, data.Reason, data.Path = true, st.Recording, st.Reason, st.Path
		if st.Size >= 0 {
			data.Size, data.SizeKnown = formatBytes(st.Size), true
		}
	}
	h.render(w, r, "settings/metrics-history.html", data)
}
