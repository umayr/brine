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

// errUsersUnreadable is a removal refused because what uses a connection could
// not be read.
var errUsersUnreadable = errors.New("the secret bindings or backup destinations cannot be read")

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
	// Unreadable says the saved connections are there but cannot be read.
	Unreadable bool
	Rows       []providerRow
	Revision   string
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
	d.Unreadable = svc.SavedBroken() != nil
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

// providerSession admits only the owner's browser session, with CSRF.
func (h *secretPages) providerSession(w http.ResponseWriter, r *http.Request, signIn string) (func(), bool) {
	done, ok := h.credentialForm(w, r, signIn)
	if !ok {
		return nil, false
	}
	if auth.RoleOf(r) != auth.RoleOwner {
		done()
		audit.Failed(w)
		h.renderAlert(w, "error", "Only the owner may change secret providers. Nothing was changed.")
		return nil, false
	}
	return done, true
}

// saveForm is providerSession plus the owner password or a fresh provider
// sign-in, as making an API token asks. A removal sends nothing anywhere, so it
// does not ask for the password.
func (h *secretPages) saveForm(w http.ResponseWriter, r *http.Request) (func(), bool) {
	done, ok := h.providerSession(w, r, "Sign in with a browser session to manage secret providers.")
	if !ok {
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
	done, ok := h.saveForm(w, r)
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
	add := id == ""
	if add {
		id = strings.TrimSpace(f.Get("name"))
	}
	if id == "" {
		h.renderAlert(w, "error", "Give the connection a name. Nothing was changed.")
		return
	}
	kind := f.Get("kind")
	saved := secretproviders.Saved{
		ID:          id,
		Kind:        kind,
		Endpoint:    strings.TrimSpace(f.Get("endpoint")),
		Mount:       strings.TrimSpace(f.Get("mount")),
		PathPrefix:  strings.TrimSpace(f.Get("path_prefix")),
		ProjectID:   strings.TrimSpace(f.Get("project_id")),
		Environment: strings.TrimSpace(f.Get("environment")),
		Folder:      strings.TrimSpace(f.Get("folder")),
		CAPem:       strings.TrimSpace(f.Get("ca_pem")),
	}
	cred := secrets.Credential{Token: f.Get("token"), ClientID: f.Get("client_id"), ClientSecret: f.Get("client_secret")}
	if err := svc.Save(saved, cred, f.Get("revision"), add); err != nil {
		h.renderProviderError(w, kind, err)
		return
	}
	audit.NoteObject(r.Context(), saved.ID)
	w.Header().Set("HX-Redirect", "/settings/secrets")
}

// removeProvider removes one saved connection, refusing one a stack's secret or
// a backup destination uses, and one from the policy file.
func (h *secretPages) removeProvider(w http.ResponseWriter, r *http.Request) {
	done, ok := h.providerSession(w, r, "Sign in with a browser session to manage secret providers.")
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
	// usersOf names the stacks and destinations that use the connection, or an
	// error where a list cannot be read.
	usersOf := func() ([]string, error) {
		users, err := h.Secrets.Store.Using(id)
		if err != nil {
			return nil, errUsersUnreadable
		}
		var names []string
		for _, stack := range users {
			names = append(names, h.Stacks.Label(stack))
		}
		places, err := h.Destinations.List()
		if err != nil {
			return nil, errUsersUnreadable
		}
		for _, place := range places {
			for _, credential := range place.Credentials {
				if b := credential.Binding(); b != nil && b.Connection == id {
					names = append(names, place.Name)
					break
				}
			}
		}
		return names, nil
	}
	names, err := usersOf()
	if err != nil {
		h.renderAlert(w, "error", "The secret bindings or backup destinations cannot be read. Nothing was changed.")
		return
	}
	if len(names) > 0 {
		h.renderAlert(w, "error", "The "+id+" connection is used by "+strings.Join(names, ", ")+". Bind those secrets elsewhere first. Nothing was removed.")
		return
	}
	// The check runs again under the remove's lock, so a bind between the check
	// and the delete is caught.
	stillUnused := func() error {
		names, err := usersOf()
		if err != nil {
			return err
		}
		if len(names) > 0 {
			return &secretproviders.InUse{Names: names}
		}
		return nil
	}
	if err := svc.Remove(id, r.PostForm.Get("revision"), stillUnused); err != nil {
		h.renderProviderError(w, "", err)
		return
	}
	audit.NoteObject(r.Context(), id)
	w.Header().Set("HX-Redirect", "/settings/secrets")
}

// renderProviderError writes one fixed, safe line for a save or remove that was
// refused. It never repeats a value, a name, a file path or the policy file.
func (h *secretPages) renderProviderError(w http.ResponseWriter, kind string, err error) {
	audit.Failed(w)
	h.renderAlert(w, "error", providerErrorText(kind, err))
}

func providerErrorText(kind string, err error) string {
	var cfg *secrets.ConfigError
	var se secrets.Error
	var inUse *secretproviders.InUse
	switch {
	case errors.As(err, &inUse):
		return "The connection is used by " + strings.Join(inUse.Names, ", ") + ". Bind those secrets elsewhere first. Nothing was removed."
	case errors.Is(err, errUsersUnreadable):
		return "The secret bindings or backup destinations cannot be read. Nothing was changed."
	case errors.Is(err, secretproviders.ErrChanged):
		return "The connections changed since this page was loaded. Reload it."
	case errors.Is(err, secretproviders.ErrFromFile):
		return "That name is set by the policy file."
	case errors.Is(err, secretproviders.ErrTaken):
		return "A connection with that name is already there."
	case errors.Is(err, secretproviders.ErrKindChange):
		return "A connection's kind cannot change."
	case errors.Is(err, secretproviders.ErrCredentialAgain):
		return "The address or certificate authority changed: give the credential again."
	case errors.Is(err, secretproviders.ErrNotFound):
		return "That connection is gone."
	case errors.Is(err, secretproviders.ErrUnreadable), errors.Is(err, secretproviders.ErrNoStore):
		return "The saved connections cannot be read or written."
	case errors.As(err, &cfg):
		return fieldMessage(cfg.Rule)
	case errors.As(err, &se):
		switch se {
		case secrets.ErrDenied:
			if kind == "vault" {
				return "Vault refused the token."
			}
			return "Infisical refused the client ID and secret."
		default:
			return "Could not reach the address or verify its certificate."
		}
	default:
		return "Not saved."
	}
}

// fieldMessage turns a configuration rule into one short line about the field it
// names, so the form speaks of its own fields and never of "<name>".
func fieldMessage(rule string) string {
	switch {
	case strings.HasPrefix(rule, "connections takes at most"):
		return "At most 256 connections."
	case strings.Contains(rule, "name under connections"):
		return "Name must be letters, digits, _, - or ., not starting with ."
	}
	field := rule
	if at := strings.IndexByte(rule, ' '); at >= 0 {
		field = rule[:at]
	}
	if i := strings.LastIndexByte(field, '.'); i >= 0 {
		field = field[i+1:]
	}
	switch field {
	case "endpoint":
		return "Address must be an https:// origin with a host, no path or query."
	case "mount":
		return "Mount must be a relative path of names."
	case "pathPrefix":
		return "Path prefix must be a relative path of names."
	case "projectId":
		return "Project ID must be letters, digits, _, - or ., not starting with ."
	case "environment":
		return "Environment must be letters, digits, _, - or ., not starting with ."
	case "folder":
		return "Folder must be / or a folder like /app/web."
	case "token":
		return "Give the token."
	case "clientId", "clientSecret":
		return "Give the client ID and secret."
	case "caPem":
		return "Certificate authority must hold certificates in PEM form."
	default:
		return "Not saved."
	}
}
