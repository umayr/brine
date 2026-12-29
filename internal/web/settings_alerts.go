package web

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

type alertKindView struct {
	webhooks.AlertKind
	Checked bool
	// Hint says what the kind needs that is not there now.
	Hint string
}

type alertView struct {
	webhooks.AlertDestination
	Label  string
	Choice []alertKindView
	Limits alertLimits
}

// alertLimit is one stack or group a destination can be limited to.
type alertLimit struct {
	Value, Label string
	Checked      bool
}

type alertLimits struct {
	Groups, Stacks []alertLimit
}

// Chosen says what a destination is told about.
func (l alertLimits) Chosen() string {
	var names []string
	for _, c := range slices.Concat(l.Groups, l.Stacks) {
		if c.Checked {
			names = append(names, c.Label)
		}
	}
	if names == nil {
		return "Everything"
	}
	return "Only " + strings.Join(names, ", ")
}

// alertLimits are the groups and stacks to choose from, ticked where d has
// them. What d names that is not there stays, so that saving does not widen it.
func (h *settingsPages) alertLimits(d webhooks.AlertDestination) (out alertLimits) {
	choice := func(chosen []string, gone string, value, label []string) []alertLimit {
		var list []alertLimit
		for i := range value {
			list = append(list, alertLimit{value[i], label[i], slices.Contains(chosen, value[i])})
		}
		for _, v := range chosen {
			if !slices.Contains(value, v) {
				list = append(list, alertLimit{v, gone, true})
			}
		}
		return list
	}
	var ids, names []string
	all, _ := h.Groups.List()
	for _, g := range all {
		ids, names = append(ids, g.ID), append(names, g.Name)
	}
	out.Groups = choice(d.Groups, "A group that is gone or cannot be read", ids, names)
	ids, names = nil, nil
	if stacks, err := h.Stacks.List(); err == nil {
		slices.SortFunc(stacks, func(a, b *store.Stack) int { return strings.Compare(a.Name, b.Name) })
		for _, st := range stacks {
			ids, names = append(ids, webhooks.StackID(st.ID, st.CreatedAt)), append(names, h.label(st))
		}
	}
	out.Stacks = choice(d.Stacks, "A stack that is gone or cannot be read", ids, names)
	return out
}

type alertSettingsData struct {
	pageData
	Off                       string // why there are no alerts
	BrowserSession, Available bool
	Lost                      bool
	Destinations              []alertView
	New                       []alertKindView
	NewLimits                 alertLimits
	// Added is the destination just added, whose test gets the focus.
	Added string
	// Warnings are the switches of what Needs attention warns of.
	Warnings []warningView
}

type warningView struct {
	warning
	S featureSwitch
}

// alertChoice is every kind of alert, ticked where chosen has it, or by
// default when chosen is nil.
func (h *settingsPages) alertChoice(chosen []string) []alertKindView {
	var out []alertKindView
	for _, k := range webhooks.AlertKinds() {
		view := alertKindView{AlertKind: k, Checked: chosen == nil && k.Default || slices.Contains(chosen, k.ID)}
		// Only the history has a disk's use while nobody looks at its host.
		if k.ID == "disk_full" && h.history() == nil {
			view.Hint = "needs Metrics history, which is off"
		}
		out = append(out, view)
	}
	return out
}

func (h *settingsPages) settingsAlerts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	d := &alertSettingsData{pageData: h.head(r, "settings"), BrowserSession: auth.CookieAuthenticated(r), New: h.alertChoice(nil), Added: r.URL.Query().Get("added")}
	if h.Webhooks == nil {
		d.Off = h.noWebhooks()
	} else if auth.IsOwner(r) {
		list, err := h.Webhooks.AlertDestinations(r.Context())
		d.Available, d.Lost = err == nil, h.Webhooks.AlertsLost()
		d.NewLimits = h.alertLimits(webhooks.AlertDestination{})
		for _, a := range list {
			d.Destinations = append(d.Destinations, alertView{a, webhooks.AlertLabel(a.Kind), h.alertChoice(a.Kinds), h.alertLimits(a)})
		}
	}
	for _, warn := range warnings {
		d.Warnings = append(d.Warnings, warningView{warn, h.switchOf(r, warn.Switch, true)})
	}
	h.render(w, "settings/alerts.html", d)
}

// alertFields are the address and key inputs of one kind of new destination.
func (h *settingsPages) alertFields(w http.ResponseWriter, r *http.Request) {
	kind := r.URL.Query().Get("kind")
	if webhooks.AlertLabel(kind) == "" {
		kind = webhooks.AlertNtfy
	}
	h.render(w, "alert-fields", map[string]any{"Kind": kind, "ID": "alert-new", "Saved": false, "Private": false})
}

// apiAlerts lists the destinations without their keys.
func (h *settingsPages) apiAlerts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case !auth.IsOwner(r):
		hooksReply(w, http.StatusForbidden, map[string]string{"error": "Only the owner can read alert destinations"})
	case h.Webhooks == nil:
		hooksReply(w, http.StatusServiceUnavailable, map[string]string{"error": "Alerts are not available. " + h.noWebhooks()})
	default:
		list, err := h.Webhooks.AlertDestinations(r.Context())
		if err != nil {
			hooksReply(w, http.StatusServiceUnavailable, map[string]string{"error": "The alert destinations cannot be read"})
			return
		}
		hooksReply(w, http.StatusOK, map[string]any{"destinations": list, "kinds": webhooks.AlertKinds()})
	}
}

// alertForm reads a change to the destinations, which only the owner's browser
// session may make. The returned function ends the submission.
func (h *settingsPages) alertForm(w http.ResponseWriter, r *http.Request) (func(), bool) {
	w.Header().Set("Cache-Control", "no-store")
	if !auth.CookieAuthenticated(r) {
		http.Error(w, "Sign in with a browser session to manage alerts.", http.StatusForbidden)
		return nil, false
	}
	if h.Webhooks == nil {
		http.Error(w, "Alerts are not available. "+h.noWebhooks(), http.StatusServiceUnavailable)
		return nil, false
	}
	_, release, ok := h.Auth.SubmissionLease(r)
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
func (h *settingsPages) alertError(w http.ResponseWriter, err error) {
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

func (h *settingsPages) alertSave(w http.ResponseWriter, r *http.Request) {
	done, ok := h.alertForm(w, r)
	if !ok {
		return
	}
	defer done()
	f := r.PostForm
	private := f.Get("private") != ""
	if private {
		audit.NoteOption(r.Context(), "private-network")
	}
	id := chi.URLParam(r, "id")
	saved, err := h.Webhooks.SaveAlertDestination(r.Context(), webhooks.AlertInput{ID: id, Name: f.Get("name"), Kind: f.Get("kind"), Address: f.Get("address"), Key: f.Get("key"), Private: private, Mail: webhooks.MailInput{Port: f.Get("port"), Encryption: f.Get("encryption"), User: f.Get("user"), From: f.Get("from"), To: f.Get("to")}, Kinds: f["kinds"], Stacks: f["stacks"], Groups: f["groups"], Origin: browserOrigin(r), Look: webhooks.Appearance{Theme: f.Get("look_theme"), Accent: f.Get("look_accent")}})
	if err != nil {
		h.alertError(w, err)
		return
	}
	page := "/settings/alerts"
	if id == "" {
		page += "?added=" + url.QueryEscape(saved.ID)
	}
	w.Header().Set("HX-Redirect", page)
}

func (h *settingsPages) alertTest(w http.ResponseWriter, r *http.Request) {
	done, ok := h.alertForm(w, r)
	if !ok {
		return
	}
	defer done()
	failure, err := h.Webhooks.TestAlert(r.Context(), chi.URLParam(r, "id"))
	switch {
	case err != nil:
		h.alertError(w, err)
	case failure != "":
		h.renderAlert(w, "error", failure)
	default:
		h.renderAlert(w, "success", "Sent.")
	}
}

func (h *settingsPages) alertDelete(w http.ResponseWriter, r *http.Request) {
	done, ok := h.alertForm(w, r)
	if !ok {
		return
	}
	defer done()
	if err := h.Webhooks.DeleteAlertDestination(r.Context(), chi.URLParam(r, "id")); err != nil {
		h.alertError(w, err)
		return
	}
	w.Header().Set("HX-Redirect", "/settings/alerts")
}
