package web

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/webhooks"
)

type alertKindView struct {
	webhooks.AlertKind
	Checked bool
}

type alertView struct {
	webhooks.AlertDestination
	Label  string
	Choice []alertKindView
}

type alertSettingsData struct {
	pageData
	On, BrowserSession, Available bool
	Destinations                  []alertView
	New                           []alertKindView
}

var alertLabels = map[string]string{webhooks.AlertNtfy: "ntfy", webhooks.AlertPushover: "Pushover", webhooks.AlertDiscord: "Discord", webhooks.AlertSlack: "Slack", webhooks.AlertWebhook: "Webhook"}

// alertChoice is every kind of alert, ticked where chosen has it, or by
// default when chosen is nil.
func alertChoice(chosen []string) []alertKindView {
	var out []alertKindView
	for _, k := range webhooks.AlertKinds() {
		out = append(out, alertKindView{k, chosen == nil && k.Default || slices.Contains(chosen, k.ID)})
	}
	return out
}

func (h *Handler) settingsAlerts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	d := &alertSettingsData{pageData: pageData{Page: "settings"}, On: h.webhooks != nil, BrowserSession: auth.CookieAuthenticated(r), New: alertChoice(nil)}
	if h.webhooks != nil && auth.IsOwner(r) {
		list, err := h.webhooks.AlertDestinations(r.Context())
		d.Available = err == nil
		for _, a := range list {
			d.Destinations = append(d.Destinations, alertView{a, alertLabels[a.Kind], alertChoice(a.Kinds)})
		}
	}
	h.render(w, r, "settings/alerts.html", d)
}

// alertFields are the address and key inputs of one kind of new destination.
func (h *Handler) alertFields(w http.ResponseWriter, r *http.Request) {
	kind := r.URL.Query().Get("kind")
	if alertLabels[kind] == "" {
		kind = webhooks.AlertNtfy
	}
	h.renderPartial(w, r, "alert-fields", map[string]any{"Kind": kind, "ID": "alert-new", "Saved": false})
}

// apiAlerts lists the destinations without their keys.
func (h *Handler) apiAlerts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case !auth.IsOwner(r):
		hooksReply(w, http.StatusForbidden, map[string]string{"error": "Only the owner can read alert destinations"})
	case h.webhooks == nil:
		hooksReply(w, http.StatusServiceUnavailable, map[string]string{"error": "Alerts are off. Start Brine with --webhooks-enabled."})
	default:
		list, err := h.webhooks.AlertDestinations(r.Context())
		if err != nil {
			hooksReply(w, http.StatusServiceUnavailable, map[string]string{"error": "The alert destinations cannot be read"})
			return
		}
		hooksReply(w, http.StatusOK, map[string]any{"destinations": list, "kinds": webhooks.AlertKinds()})
	}
}

// alertForm reads a change to the destinations, which only the owner's browser
// session may make. The returned function ends the submission.
func (h *Handler) alertForm(w http.ResponseWriter, r *http.Request) (func(), bool) {
	w.Header().Set("Cache-Control", "no-store")
	if h.auth == nil || !auth.CookieAuthenticated(r) {
		http.Error(w, "Sign in with a browser session to manage alerts.", http.StatusForbidden)
		return nil, false
	}
	if h.webhooks == nil {
		http.Error(w, "Alerts are off. Start Brine with --webhooks-enabled.", http.StatusServiceUnavailable)
		return nil, false
	}
	_, release, ok := h.auth.SubmissionLease(r)
	if !ok {
		http.Error(w, "Session expired", http.StatusForbidden)
		return nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if r.ParseForm() != nil {
		release()
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return nil, false
	}
	return release, true
}

// alertError says what went wrong in a fixed sentence.
func (h *Handler) alertError(w http.ResponseWriter, err error) {
	var invalid webhooks.AlertInvalid
	message := "Alert destinations cannot be saved or read."
	switch {
	case errors.As(err, &invalid):
		message = string(invalid)
	case errors.Is(err, webhooks.ErrNotFound):
		message = "This destination is gone. Reload the page."
	case errors.Is(err, webhooks.ErrCapacity):
		message = "No more destinations can be added."
	}
	h.renderAlert(w, "error", message)
}

// browserOrigin is where the owner's browser reaches Brine, which messages link
// to. It is empty when the browser did not say.
func browserOrigin(r *http.Request) string {
	u, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || len(u.Host) > 260 || strings.ContainsAny(u.Host, " <>\"\\|") {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func (h *Handler) alertSave(w http.ResponseWriter, r *http.Request) {
	done, ok := h.alertForm(w, r)
	if !ok {
		return
	}
	defer done()
	f := r.PostForm
	_, err := h.webhooks.SaveAlertDestination(r.Context(), webhooks.AlertInput{ID: chi.URLParam(r, "id"), Name: f.Get("name"), Kind: f.Get("kind"), Address: f.Get("address"), Key: f.Get("key"), Kinds: f["kinds"], Origin: browserOrigin(r)})
	if err != nil {
		h.alertError(w, err)
		return
	}
	w.Header().Set("HX-Redirect", "/settings/alerts")
}

func (h *Handler) alertTest(w http.ResponseWriter, r *http.Request) {
	done, ok := h.alertForm(w, r)
	if !ok {
		return
	}
	defer done()
	failure, err := h.webhooks.TestAlert(r.Context(), chi.URLParam(r, "id"))
	switch {
	case err != nil:
		h.alertError(w, err)
	case failure != "":
		h.renderAlert(w, "error", failure)
	default:
		h.renderAlert(w, "success", "Sent.")
	}
}

func (h *Handler) alertDelete(w http.ResponseWriter, r *http.Request) {
	done, ok := h.alertForm(w, r)
	if !ok {
		return
	}
	defer done()
	if err := h.webhooks.DeleteAlertDestination(r.Context(), chi.URLParam(r, "id")); err != nil {
		h.alertError(w, err)
		return
	}
	w.Header().Set("HX-Redirect", "/settings/alerts")
}
