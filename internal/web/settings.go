package web

import "net/http"

// settingsPages are the settings that no other area has.
type settingsPages struct{ *Handler }

func (h *settingsPages) routes(r router) {
	r.short.Get("/settings", h.settingsAppearance)
	r.short.Get("/settings/live-updates", h.settingsLiveUpdates)
	r.short.Get("/settings/logs", h.settingsLogs)
	r.short.Get("/settings/general", h.settingsGeneral)
	r.short.Get("/settings/export", h.exportSettings)
	r.short.Post("/settings/switches/{name}", h.saveSwitch)
	r.short.Post("/settings/general", h.settingsCredentials)
	r.short.Get("/settings/git", h.settingsGit)
	r.short.Post("/settings/git", h.gitSave)
	r.short.Post("/settings/git/defaults", h.gitDefaultsSave)
	r.short.Post("/settings/git/fingerprint", h.gitFingerprint)
	r.short.Post("/settings/git/delete", h.gitDelete)
	r.short.Get("/settings/registries", h.settingsRegistries)
	r.short.Post("/settings/registries", h.registrySave)
	r.short.Post("/settings/registries/delete", h.registryDelete)
	r.short.Post("/settings/registries/test", h.registryTest)
	r.short.Get("/settings/alerts", h.settingsAlerts)
	r.short.Get("/settings/alerts/fields", h.alertFields)
	r.short.Post("/settings/alerts", h.alertSave)
	r.short.Post("/settings/alerts/{id}", h.alertSave)
	r.short.Post("/settings/alerts/{id}/test", h.alertTest)
	r.short.Post("/settings/alerts/{id}/delete", h.alertDelete)
	r.short.Get("/api/alerts", h.apiAlerts)
	h.webhookRoutes(r)
}

// settingsAppearance exposes browser-local preferences, not server configuration.
// Rendering this page never queries the engine or evaluates stack source.
func (h *settingsPages) settingsAppearance(w http.ResponseWriter, r *http.Request) {
	h.render(w, "settings/appearance.html", h.head(r, "settings"))
}

func (h *settingsPages) settingsLiveUpdates(w http.ResponseWriter, r *http.Request) {
	h.render(w, "settings/live-updates.html", h.head(r, "settings"))
}

func (h *settingsPages) settingsLogs(w http.ResponseWriter, r *http.Request) {
	h.render(w, "settings/logs.html", h.head(r, "settings"))
}
