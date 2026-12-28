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
	// Agents is "Upgrade agents by themselves".
	Agents bool
	// Days is the default wait of update rules.
	Days int
}

func (h *updatePages) settingsUpdates(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	data := &updatesSettingsData{pageData: h.head(r, "settings")}
	if c := h.Deploys.Updates(); c != nil {
		data.Available, data.On, data.Unreadable, data.Days = true, c.Enabled(), c.Err() != nil, c.DefaultWait()
		data.Agents = c.UpgradesAgents()
	}
	h.render(w, "settings/updates.html", data)
}

// saveUpdates turns the background checks and the upgrading of agents on or
// off, and sets the default wait of update rules.
func (h *updatePages) saveUpdates(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	c := h.Deploys.Updates()
	if c == nil {
		http.NotFound(w, r)
		return
	}
	if !auth.IsOwner(r) || !auth.CookieAuthenticated(r) {
		http.Error(w, "Sign in with a browser session to change this.", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderAlert(w, "error", "The form could not be read. Nothing was changed.")
		return
	}
	file := h.File.Updates
	if file.Check != nil && r.PostForm.Has("enabled") || file.WaitDays != nil && r.PostForm.Has("days") ||
		file.UpgradeAgents != nil && r.PostForm.Has("upgrade_agents") {
		h.renderAlert(w, "error", setByFile)
		return
	}
	// What the file names is not written over what is saved.
	days, err := c.DefaultWait(), error(nil)
	if file.WaitDays == nil {
		days, err = strconv.Atoi(r.PostFormValue("days"))
	}
	if err != nil || days < 0 || days > updates.MaxWaitDays {
		h.renderAlert(w, "error", "Give a number of days from 0 to 30. Nothing was changed.")
		return
	}
	// A checkbox that is off sends nothing.
	on, agents := r.PostFormValue("enabled") == "on", r.PostFormValue("upgrade_agents") == "on"
	if file.WaitDays == nil {
		err = c.SetDefaultWait(days)
	}
	if err == nil && file.Check == nil && on != c.Enabled() {
		err = c.SetEnabled(on)
	}
	if err == nil && file.UpgradeAgents == nil {
		err = c.SetUpgradesAgents(agents)
	}
	if err != nil {
		log.Printf("update checks setting: %v", err)
		h.renderAlert(w, "error", "The settings could not be saved.")
		return
	}
	h.renderAlert(w, "success", "Saved.")
}
