package web

import (
	"log"
	"net/http"
	"strconv"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/updates"
)

type updatesSettingsData struct {
	pageData
	Available, On, Unreadable bool
	// Days is the default wait of update rules.
	Days int
}

func (h *updatePages) settingsUpdates(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	data := &updatesSettingsData{pageData: h.head(r, "settings")}
	if c := h.Deploys.Updates(); c != nil {
		data.Available, data.On, data.Unreadable, data.Days = true, c.Enabled(), c.Err() != nil, c.DefaultWait()
	}
	h.render(w, "settings/updates.html", data)
}

// updatesChange admits an owner's browser session to change these settings.
func (h *updatePages) updatesChange(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	if h.Deploys.Updates() == nil {
		http.NotFound(w, r)
		return false
	}
	if !auth.IsOwner(r) || !auth.CookieAuthenticated(r) {
		http.Error(w, "Sign in with a browser session to change this.", http.StatusForbidden)
		return false
	}
	return true
}

func (h *updatePages) saved(w http.ResponseWriter, err error) {
	if err != nil {
		log.Printf("update checks setting: %v", err)
		http.Error(w, "The setting could not be saved.", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// settingsImageUpdates turns the background checks on or off.
func (h *updatePages) settingsImageUpdates(w http.ResponseWriter, r *http.Request) {
	if h.updatesChange(w, r) {
		// A checkbox that is off sends nothing.
		h.saved(w, h.Deploys.Updates().SetEnabled(r.PostFormValue("enabled") == "on"))
	}
}

// settingsUpdateWait sets the default wait of update rules.
func (h *updatePages) settingsUpdateWait(w http.ResponseWriter, r *http.Request) {
	if !h.updatesChange(w, r) {
		return
	}
	days, err := strconv.Atoi(r.PostFormValue("days"))
	if err != nil || days < 0 || days > updates.MaxWaitDays {
		http.Error(w, "Give a number of days from 0 to 30. Nothing was changed.", http.StatusBadRequest)
		return
	}
	h.saved(w, h.Deploys.Updates().SetDefaultWait(days))
}
