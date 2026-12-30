package web

import (
	"cmp"
	"log/slog"
	"net/http"
	"strings"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/jobclock"
)

// Settings, Reliability: the time zone of a job's schedule that names none. An
// owner's browser session sets it.

type timeZoneData struct {
	// Set is what an owner chose, and Else what counts without it.
	Set, Else string
	ByFile    bool
	// Unreadable is a saved setting that cannot be read.
	Unreadable bool
}

func (h *updatePages) timeZoneOf() *timeZoneData {
	zone, from, err := h.Deploys.TimeZone()
	switch {
	case err != nil:
		return &timeZoneData{Unreadable: true}
	case from == jobclock.FromSettings || from == jobclock.FromFile:
		return &timeZoneData{Set: zone, ByFile: from == jobclock.FromFile}
	}
	return &timeZoneData{Else: zone}
}

func (h *updatePages) timeZoneSave(w http.ResponseWriter, r *http.Request) {
	done, ok := h.credentialForm(w, r, "Sign in with a browser session to change these settings.")
	if !ok {
		return
	}
	defer done()
	if d := h.timeZoneOf(); d.ByFile {
		h.renderAlert(w, "error", setByFile)
		return
	}
	zone := strings.TrimSpace(r.PostForm.Get("zone"))
	if zone != "" {
		if _, err := jobclock.Zone(zone); err != nil {
			audit.Failed(w)
			h.renderAlert(w, "error", "Not a time zone. Write a name such as Europe/Berlin. Nothing was changed.")
			return
		}
	}
	if err := h.Deploys.SetTimeZone(zone); err != nil {
		slog.Warn("the time zone was not saved", "err", err)
		audit.Failed(w)
		h.renderAlert(w, "error", "The time zone could not be saved. Nothing was changed.")
		return
	}
	now, _, _ := h.Deploys.TimeZone()
	h.renderAlert(w, "success", "Saved. Schedules use "+cmp.Or(now, "UTC")+".")
}
