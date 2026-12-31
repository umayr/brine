package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/switches"
)

// featureSwitch is a switch as a Settings page shows it.
type featureSwitch struct {
	Name switches.Name
	switches.State
	// May says this session can change it. Password asks for the owner's with
	// what weakens protection, and Person names it as the owner's.
	May, Password, Person bool
	CSRF                  string
	// Damaged says the saved switches cannot be used.
	Damaged     bool
	Error, Done string
}

// switchAnswerKey carries why a change was refused to the page that shows the
// switch.
type switchAnswerKey struct{}

// switchOf is name for the request's page. Where no switches are given, what
// is there is on.
func (h *Handler) switchOf(r *http.Request, name switches.Name, there bool) featureSwitch {
	v := featureSwitch{Name: name, State: switches.State{On: there}, CSRF: h.Auth.CSRFFor(r)}
	if h.Switches == nil {
		return v
	}
	v.State = h.Switches.State(name)
	v.May = auth.IsOwner(r) && auth.CookieAuthenticated(r)
	if v.May {
		v.Person = h.Auth.Person(r) != ""
		v.Password = !v.Person || !h.Auth.FreshSignIn(r)
	}
	v.Damaged = h.Switches.Damaged() != nil && v.By == "" && name != switches.MetricsHistory && !warningSwitch(name)
	if r.URL.Query().Get("saved") == string(name) {
		v.Done = "Saved."
	}
	// A page with several switches says it at the one that was refused.
	if posted := chi.URLParam(r, "name"); posted == "" || posted == string(name) {
		v.Error, _ = r.Context().Value(switchAnswerKey{}).(string)
	}
	return v
}

// backupChange is what a form of the Backup page asks for. A nil part stays.
type backupChange struct {
	on    *bool
	every *time.Duration
	keep  *int
}

// saveSwitch turns a feature on or off. What weakens protection needs what
// making a token needs.
func (h *settingsPages) saveSwitch(w http.ResponseWriter, r *http.Request) {
	if !ownerHere(w, r) {
		return
	}
	name := switches.Name(chi.URLParam(r, "name"))
	var page http.HandlerFunc
	href := "/settings/general"
	switch name {
	case switches.Webhooks:
		page, href = h.webhooksPage, "/settings/webhooks"
	case switches.MetricsHistory:
		page, href = h.hosts.settingsMetricsHistory, "/settings/metrics-history"
	case switches.Backup:
		page, href = h.backups.settingsBackup, "/settings/backup"
	case switches.Metrics:
		page = h.settingsGeneral
	case switches.Console:
		page, href = h.hosts.showOwnHost, hostsPath+"/"+hostdeploy.LocalHost
	case switches.CloneWithGit:
		page, href = h.settingsGit, "/settings/git"
	default:
		if warningSwitch(name) {
			page, href = h.settingsAlerts, "/settings/alerts"
		}
	}
	if h.Switches == nil || page == nil {
		http.NotFound(w, r)
		return
	}
	refuse := func(status int, why string) {
		r = r.WithContext(context.WithValue(r.Context(), switchAnswerKey{}, sentence(why)+". Nothing was changed."))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		page(w, r)
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if r.ParseForm() != nil {
		refuse(http.StatusBadRequest, "the form could not be read")
		return
	}
	state := h.Switches.State(name)
	on := r.PostForm.Get("on") == "on"
	// A disabled box sends nothing, so one that is sent was not this page's.
	if state.Fixed() && (name != switches.Backup || r.PostForm.Has("on")) {
		refuse(http.StatusConflict, switches.ErrFixed.Error())
		return
	}
	var change backupChange
	var weakens bool
	switch name {
	case switches.Console, switches.Metrics, switches.CloneWithGit:
		weakens = on && !state.On
	case switches.Webhooks:
		weakens = !on && state.On
	case switches.Backup:
		now := h.Switches.Schedule()
		if !state.Fixed() {
			change.on = &on
			weakens = !on && state.On
		}
		if typed := r.PostForm.Get("every"); typed != "" {
			seconds, err := strconv.ParseUint(typed, 10, 32)
			if err != nil {
				refuse(http.StatusBadRequest, switches.ErrInvalid.Error())
				return
			}
			if every := time.Duration(seconds) * time.Second; every != now.Every {
				change.every = &every
				// By hand only, or less often than before.
				weakens = weakens || every == 0 || now.Every != 0 && every > now.Every
			}
		}
		if typed := r.PostForm.Get("keep"); typed != "" {
			keep, err := strconv.Atoi(typed)
			if err != nil {
				refuse(http.StatusBadRequest, switches.ErrInvalid.Error())
				return
			}
			if keep != now.Keep {
				change.keep = &keep
				weakens = weakens || keep < now.Keep
			}
		}
	}
	if weakens {
		if err := h.Auth.Confirm(r, r.PostForm.Get("password")); err != nil {
			refuse(tokenStatus(err), err.Error())
			return
		}
	}
	var err error
	if name == switches.Backup {
		err = h.Switches.SaveBackup(change.on, change.every, change.keep)
	} else {
		err = h.Switches.Turn(name, on)
	}
	switch {
	case errors.Is(err, switches.ErrFixed):
		refuse(http.StatusConflict, err.Error())
		return
	case errors.Is(err, switches.ErrInvalid):
		refuse(http.StatusBadRequest, err.Error())
		return
	case err != nil:
		refuse(http.StatusInternalServerError, "the switch could not be saved")
		return
	}
	saved := "off"
	if h.Switches.On(name) {
		saved = "on"
	}
	if name == switches.Backup {
		now := h.Switches.Schedule()
		saved += ", every " + now.Every.String() + ", keep " + strconv.Itoa(now.Keep)
	}
	audit.NoteOption(r.Context(), saved)
	http.Redirect(w, r, href+"?saved="+string(name), http.StatusSeeOther)
}
