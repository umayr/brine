package web

import (
	"errors"
	"net/http"
	"strings"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/secretproviders"
	"github.com/umayr/brine/internal/secrets"
)

type providerRow struct {
	secretproviders.Connection
	// Saved is the connection's full non-secret fields, for the change form; nil
	// for one from the policy file, which no page may change.
	Saved *secretproviders.Saved
}

type secretSettingsData struct {
	pageData
	Available, BrowserSession, Owner bool
	// Password and Person are what ui/password needs: an owner signed in
	// through the provider need not give the local owner's password while their
	// sign-in is fresh.
	Password, Person bool
	Rows             []providerRow
	Revision         string
}

func (h *secretPages) secretSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	d := secretSettingsData{pageData: h.head(r, "settings"), BrowserSession: auth.CookieAuthenticated(r)}
	d.Owner = auth.RoleOf(r) == auth.RoleOwner
	if d.Owner {
		d.Person = h.Auth.Person(r) != ""
		d.Password = !d.Person || !h.Auth.FreshSignIn(r)
	}
	svc := h.Secrets.Service()
	if svc == nil {
		h.render(w, "settings/secrets.html", &d)
		return
	}
	d.Available = true
	d.Revision = svc.Revision()
	for _, c := range svc.List() {
		row := providerRow{Connection: c}
		if !c.FromFile {
			if saved, ok, err := svc.Get(c.ID); err == nil && ok {
				row.Saved = &saved
			}
		}
		d.Rows = append(d.Rows, row)
	}
	h.render(w, "settings/secrets.html", &d)
}

// providerForm admits only the owner's browser session, with CSRF and the owner
// password or a fresh provider sign-in, as making an API token asks.
func (h *secretPages) providerForm(w http.ResponseWriter, r *http.Request) (func(), bool) {
	done, ok := h.credentialForm(w, r, "Sign in with a browser session to manage secret providers.")
	if !ok {
		return nil, false
	}
	if auth.RoleOf(r) != auth.RoleOwner {
		done()
		audit.Failed(w)
		h.renderAlert(w, "error", "Only the owner may change secret providers. Nothing was changed.")
		return nil, false
	}
	if err := h.Auth.Confirm(r, r.PostForm.Get("password")); err != nil {
		done()
		audit.Failed(w)
		h.renderAlert(w, "error", sentence(err.Error())+" Nothing was changed.")
		return nil, false
	}
	return done, true
}

// saveProvider adds or changes one saved connection. It tries the connection
// first and writes nothing when that fails.
func (h *secretPages) saveProvider(w http.ResponseWriter, r *http.Request) {
	done, ok := h.providerForm(w, r)
	if !ok {
		return
	}
	defer done()
	svc := h.Secrets.Service()
	if svc == nil {
		h.renderAlert(w, "error", "Secret providers are not available. Nothing was changed.")
		return
	}
	f := r.PostForm
	id := strings.TrimSpace(f.Get("id"))
	if id == "" { // a new connection: its name is its ID
		id = strings.TrimSpace(f.Get("name"))
	}
	if id == "" {
		h.renderAlert(w, "error", "Give the connection a name. Nothing was changed.")
		return
	}
	saved := secretproviders.Saved{
		ID:          id,
		Kind:        f.Get("kind"),
		Endpoint:    strings.TrimSpace(f.Get("endpoint")),
		Mount:       strings.TrimSpace(f.Get("mount")),
		PathPrefix:  strings.TrimSpace(f.Get("path_prefix")),
		ProjectID:   strings.TrimSpace(f.Get("project_id")),
		Environment: strings.TrimSpace(f.Get("environment")),
		Folder:      strings.TrimSpace(f.Get("folder")),
		CAPem:       strings.TrimSpace(f.Get("ca_pem")),
	}
	cred := secrets.Credential{Token: f.Get("token"), ClientID: f.Get("client_id"), ClientSecret: f.Get("client_secret")}
	// An edit keeps the saved credential when the field is left empty, unless
	// something deciding where or how the credential is sent changed: then it
	// must be typed again.
	if existing, isEdit, err := svc.Get(saved.ID); err != nil {
		h.renderAlert(w, "error", "The saved connections cannot be read. Nothing was changed.")
		return
	} else if isEdit {
		credentialEmpty := cred.Token == "" && cred.ClientID == "" && cred.ClientSecret == ""
		sensitiveChanged := existing.Kind != saved.Kind || existing.Endpoint != saved.Endpoint || existing.CAPem != saved.CAPem
		switch {
		case sensitiveChanged && credentialEmpty:
			h.renderAlert(w, "error", "The address or certificate authority changed: give the credential again. Nothing was changed.")
			return
		case !sensitiveChanged && credentialEmpty:
			kept, ok, err := svc.Credential(saved.ID)
			if err != nil {
				h.renderAlert(w, "error", "The saved credential cannot be read. Nothing was changed.")
				return
			}
			if ok {
				cred = kept
			}
		}
	}
	if err := svc.Save(saved, cred, f.Get("revision")); err != nil {
		h.renderProviderError(w, err)
		return
	}
	audit.NoteObject(r.Context(), saved.ID)
	w.Header().Set("HX-Redirect", "/settings/secrets")
}

// removeProvider removes one saved connection, refusing one a stack's secret
// uses, and one from the policy file.
func (h *secretPages) removeProvider(w http.ResponseWriter, r *http.Request) {
	done, ok := h.providerForm(w, r)
	if !ok {
		return
	}
	defer done()
	svc := h.Secrets.Service()
	if svc == nil {
		h.renderAlert(w, "error", "Secret providers are not available. Nothing was changed.")
		return
	}
	id := strings.TrimSpace(r.PostForm.Get("id"))
	if users, err := h.Secrets.Store.Using(id); err != nil {
		h.renderAlert(w, "error", "The secret bindings cannot be read. Nothing was changed.")
		return
	} else if len(users) > 0 {
		var names []string
		for _, stack := range users {
			names = append(names, h.Stacks.Label(stack))
		}
		h.renderAlert(w, "error", "The "+id+" connection is used by "+strings.Join(names, ", ")+". Bind those secrets elsewhere first. Nothing was removed.")
		return
	}
	if err := svc.Remove(id, r.PostForm.Get("revision")); err != nil {
		h.renderProviderError(w, err)
		return
	}
	audit.NoteObject(r.Context(), id)
	w.Header().Set("HX-Redirect", "/settings/secrets")
}

// renderProviderError writes one fixed, safe line for a save or remove that was
// refused. No value is ever repeated.
func (h *secretPages) renderProviderError(w http.ResponseWriter, err error) {
	audit.Failed(w)
	var cfg *secrets.ConfigError
	var se secrets.Error
	switch {
	case errors.Is(err, secretproviders.ErrChanged):
		h.renderAlert(w, "error", "The connections changed since this page was loaded. Reload it. Nothing was changed.")
	case errors.Is(err, secretproviders.ErrFromFile):
		h.renderAlert(w, "error", "That connection is set by the policy file. Nothing was changed.")
	case errors.Is(err, secretproviders.ErrNotFound):
		h.renderAlert(w, "error", "That connection is gone. Nothing was changed.")
	case errors.Is(err, secretproviders.ErrUnreadable), errors.Is(err, secretproviders.ErrNoStore):
		h.renderAlert(w, "error", "The saved connections cannot be read or written. Nothing was changed.")
	case errors.As(err, &cfg):
		h.renderAlert(w, "error", "Not saved: "+sentence(cfg.Rule)+" Nothing was changed.")
	case errors.As(err, &se):
		h.renderAlert(w, "error", "Not saved: "+sentence(se.Error())+" Nothing was changed.")
	default:
		h.renderAlert(w, "error", "Not saved. Nothing was changed.")
	}
}
