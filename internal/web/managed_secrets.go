package web

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secretproviders"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/store"
)

// secretPages are the secrets and the variables of the stacks.
type secretPages struct{ *Handler }

func (h *secretPages) routes(r router) {
	r.short.Get("/settings/secrets", h.secretSettings)
	r.short.Post("/settings/secrets", h.saveProvider)
	r.short.Post("/settings/secrets/remove", h.removeProvider)
	r.short.Get("/web/stacks/{host}/{name}/managed-secrets", h.managedSecrets)
	r.short.Get("/web/stacks/{host}/{name}/needed-secrets", h.neededSecrets)
	r.short.Get("/web/stacks/{host}/{name}/variables", h.stackVariablesTab)
	r.short.Post("/stacks/{host}/{name}/managed-secrets", h.saveManagedSecret)
	r.short.Post("/stacks/{host}/{name}/managed-secrets/typed", h.typedSecret)
	r.short.Get("/variables", h.variablesPage)
	r.short.Post("/variables", h.variablesSave)
	r.short.Get("/stacks/{host}/{name}/variables", h.variablesPage)
	r.short.Post("/stacks/{host}/{name}/variables", h.variablesSave)
}

type managedSecretRow struct {
	Name, Connection, Reference, Status string
	Declared, Managed                   bool
	// Binding is a managed row's, which its form starts from.
	Binding secretfiles.Binding
	// Typed is a typed value, by whom and when. Retype says why it has to be
	// set again.
	Typed   bool
	By      string
	At      time.Time
	Retype  string
	Removed bool // Brine's file, to be removed by the next operation
}

type managedSecretsData struct {
	Ref        string // the stack's "host/name"
	Name, CSRF string
	// Where names the machine whose file status is shown: Brine's own, or the
	// paired host a stack deploys to.
	Where       string
	Revision    int64
	Rows        []managedSecretRow
	Connections []secretproviders.Connection
	// Unavailable means the bindings themselves could not be read.
	Unavailable, DeclaredUnavailable bool
	// Conflict says why grants of one secret keep the granted ones from being
	// read, or "".
	Conflict string
	// NameRefused is why the stack can have no secret files, or "".
	NameRefused string
	// CanType offers the field to type a value in, and CanBind the bindings to a
	// provider, which only an owner sees or changes.
	CanType, CanBind bool
	// Notice answers a typed value's save, in the tone Tone.
	Notice, Tone string
}

// secretsNameRefused says why a stack of this name can have no secret files,
// which Dill takes only for some of the names a stack may have.
func secretsNameRefused(stack string) string {
	if secretfiles.ValidName(stack) {
		return ""
	}
	return "This stack cannot use secrets: for that, a stack name starts with a letter and has no “_”."
}

func (h *secretPages) managedSecrets(w http.ResponseWriter, r *http.Request) {
	if d, ok := h.askSecretsPanel(w, r); ok {
		h.render(w, "managed-secrets", d)
	}
}

// askSecretsPanel is the panel of the stack a GET names. Without one it has
// answered.
func (h *secretPages) askSecretsPanel(w http.ResponseWriter, r *http.Request) (managedSecretsData, bool) {
	var none managedSecretsData
	w.Header().Set("Cache-Control", "no-store")
	id, ok := h.stackAt(w, r)
	if !ok {
		return none, false
	}
	unlock, ok := h.readStack(w, r, id)
	if !ok {
		return none, false
	}
	defer unlock()
	stack, err := h.Stacks.Get(id)
	if err != nil {
		http.Error(w, "Stack unavailable", http.StatusNotFound)
		return none, false
	}
	return h.secretsPanel(r, stack, unlock), true
}

type neededSecretsData struct {
	Ref    string // the stack's "host/name"
	Names  []string
	CanSet bool
}

// neededSecrets is the stack page's line of the secrets that have no value yet,
// empty when there are none or that cannot be known.
func (h *secretPages) neededSecrets(w http.ResponseWriter, r *http.Request) {
	panel, ok := h.askSecretsPanel(w, r)
	if !ok {
		return
	}
	d := neededSecretsData{Ref: panel.Ref, CanSet: panel.CanType}
	for _, row := range panel.Rows {
		if row.needed() {
			d.Names = append(d.Names, row.Name)
		}
	}
	h.render(w, "needed-secrets", d)
}

// needed is whether a Plan would be refused because this secret has no value.
// Brine writes a bound one before the Plan, and a file status that was not read
// says nothing.
func (r managedSecretRow) needed() bool {
	if !r.Declared || r.Managed || r.Status == "" || r.Status == string(host.SecretUnavailable) {
		return false
	}
	// Retype is a typed value that a Plan refuses though its file is there.
	return r.Status != string(host.SecretPresent) || r.Retype != ""
}

// secretsPanel is the stack's Secrets panel. The caller holds the stack, and may
// let go of it in read, called once the source is read.
func (h *secretPages) secretsPanel(r *http.Request, stack *store.Stack, read func()) managedSecretsData {
	name := stack.Name
	d := managedSecretsData{Ref: h.at(stack), Name: name, Where: h.machineName(r.Context()), NameRefused: secretsNameRefused(name)}
	d.CSRF = h.Auth.CSRFFor(r)
	d.CanBind = mayOf(r).CanOwn()
	if d.CanBind && h.Secrets.Providers() != nil {
		d.Connections = h.Secrets.Providers().ManagedConnections()
	}
	snapshot, err := h.Secrets.Store.Load(stack.ID)
	if err != nil {
		d.Unavailable = true
		return d
	}
	d.Revision = snapshot.Revision
	// The files are on the stack's host: a paired host, or this machine.
	declared, err := h.Deploys.DeclaredSecrets(r.Context(), stack)
	d.DeclaredUnavailable = err != nil
	if conflict, ok := errors.AsType[*secretfiles.Error](err); ok && errors.Is(conflict, secretfiles.ErrConflictingGrants) {
		d.Conflict = conflict.Reason + "."
	}
	read()
	if stack.Host != "" {
		d.Where = h.hostName(stack.Host)
	}
	host, deploys := h.Deploys.Host(stack)
	h.Deploys.SecretStatus(r.Context(), stack, declared)
	d.CanType = deploys && d.NameRefused == "" && auth.CookieAuthenticated(r)
	rows := map[string]*managedSecretRow{}
	for _, s := range declared {
		rows[s.Name] = &managedSecretRow{Name: s.Name, Declared: true, Status: s.Status}
	}
	row := func(secret string) *managedSecretRow {
		if rows[secret] == nil {
			rows[secret] = &managedSecretRow{Name: secret}
		}
		return rows[secret]
	}
	for secret, b := range snapshot.Bindings {
		row := row(secret)
		if !b.Typed() {
			row.Managed = true
			if d.CanBind {
				row.Connection, row.Reference, row.Binding = b.Connection, bindingReference(b), b
			}
			continue
		}
		row.Typed, row.By, row.At = true, b.Actor, b.UpdatedAt
		switch {
		case !deploys:
		case b.Target != hostdeploy.SecretTarget(host):
			row.Retype = "Typed for another host. Set it again for " + d.Where + "."
		case !b.Confirmed:
			row.Retype = "Not known whether it was written. Set it again."
		case row.Status != "" && row.Status != "present":
			row.Retype = "Set it again."
		}
	}
	if deploys {
		written, err := h.Secrets.Store.Written(stack.ID, hostdeploy.SecretTarget(host))
		if err != nil {
			d.Unavailable = true
			return d
		}
		for _, secret := range written {
			if _, ok := snapshot.Bindings[secret]; !ok {
				row(secret).Removed = true
			}
		}
	}
	for _, row := range rows {
		d.Rows = append(d.Rows, *row)
	}
	slices.SortFunc(d.Rows, func(a, b managedSecretRow) int { return strings.Compare(a.Name, b.Name) })
	return d
}

// NoBinding is what a form for a new binding starts from.
func (managedSecretsData) NoBinding() secretfiles.Binding { return secretfiles.Binding{} }

// Folder is where the Infisical folder of a binding form starts: the bound one,
// else that of the connection the form opens on, else the root.
func (d managedSecretsData) Folder(b secretfiles.Binding) string {
	if b.Folder != "" {
		return b.Folder
	}
	for _, c := range d.Connections {
		if (c.ID == b.Connection || b.Connection == "") && c.Folder != "" {
			return c.Folder
		}
		if b.Connection == "" {
			break
		}
	}
	return "/"
}

// Kind is the provider whose fields a binding form opens on.
func (d managedSecretsData) Kind(b secretfiles.Binding) string {
	for _, c := range d.Connections {
		if c.ID == b.Connection {
			return c.Kind
		}
	}
	if len(d.Connections) == 0 {
		return ""
	}
	return d.Connections[0].Kind
}

func bindingReference(b secretfiles.Binding) string {
	var text string
	if b.Kind == secrets.KindVault {
		text = "Vault · " + b.Path + " / " + b.Key
	} else {
		folder := b.Folder
		if folder == "" {
			folder = "(configured folder)"
		}
		text = "Infisical · " + folder + " / " + b.Key
	}
	if b.Revision != 0 {
		return text + " · version " + strconv.FormatUint(b.Revision, 10)
	}
	return text + " · current version"
}

func (h *secretPages) saveManagedSecret(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !auth.CookieAuthenticated(r) {
		http.Error(w, "Browser authentication required", http.StatusForbidden)
		return
	}
	name := chi.URLParam(r, "name")
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, ok := h.admitStack(w, r, id)
	if !ok {
		return
	}
	defer unlock()
	if _, err := h.Stacks.Get(id); err != nil {
		http.Error(w, "Stack unavailable", http.StatusNotFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if r.URL.RawQuery != "" || r.ParseForm() != nil {
		http.Error(w, "Invalid reference", http.StatusBadRequest)
		return
	}
	allowed := map[string]bool{"_csrf": true, "_stack": true, "revision": true, "action": true, "name": true, "connection": true, "vaultPath": true, "property": true, "folder": true, "key": true, "version": true}
	for k, v := range r.PostForm {
		if !allowed[k] || len(v) != 1 {
			http.Error(w, "Invalid reference fields", http.StatusBadRequest)
			return
		}
	}
	form := r.PostForm
	revision, err := strconv.ParseInt(form.Get("revision"), 10, 64)
	if err != nil || revision < 0 {
		http.Error(w, "Invalid revision", http.StatusBadRequest)
		return
	}
	var binding *secretfiles.Binding
	switch form.Get("action") {
	case "delete":
	case "save":
		binding = &secretfiles.Binding{Connection: form.Get("connection")}
		var connections []secretproviders.Connection
		if h.Secrets.Providers() != nil {
			connections = h.Secrets.Providers().ManagedConnections()
		}
		i := slices.IndexFunc(connections, func(c secretproviders.Connection) bool { return c.ID == binding.Connection })
		if i < 0 {
			http.Error(w, "Connection unavailable", http.StatusBadRequest)
			return
		}
		if v := form.Get("version"); v != "" {
			if binding.Revision, err = strconv.ParseUint(v, 10, 64); err != nil {
				http.Error(w, "Invalid provider version", http.StatusBadRequest)
				return
			}
		}
		if connections[i].Kind == "Vault KV v2" {
			binding.Kind, binding.Path, binding.Key = secrets.KindVault, form.Get("vaultPath"), form.Get("property")
		} else {
			binding.Kind, binding.Folder, binding.Key = secrets.KindInfisical, form.Get("folder"), form.Get("key")
		}
	default:
		http.Error(w, "Invalid action", http.StatusBadRequest)
		return
	}
	ctx, release, ok := h.Auth.SubmissionLease(r)
	if !ok {
		http.Error(w, "Session unavailable", http.StatusForbidden)
		return
	}
	defer release()
	if ctx.Err() != nil {
		http.Error(w, "Session unavailable", http.StatusForbidden)
		return
	}
	if why := secretsNameRefused(name); why != "" && binding != nil {
		http.Error(w, why, http.StatusBadRequest)
		return
	}
	made, ok := h.changing(w, r, id)
	if !ok {
		return
	}
	defer made()
	switch err := h.Secrets.Store.Set(id, form.Get("name"), revision, h.Auth.User(r), binding); {
	case errors.Is(err, secretfiles.ErrTyped):
		http.Error(w, "That secret has a typed value. Remove it first.", http.StatusConflict)
	case errors.Is(err, secretfiles.ErrBadBinding):
		http.Error(w, "Invalid reference. Secret names use lowercase letters, digits and hyphens, starting with a letter.", http.StatusBadRequest)
	case errors.Is(err, secretfiles.ErrRevision), errors.Is(err, secretfiles.ErrNoSuchEntry):
		http.Error(w, "Bindings changed; reload before saving", http.StatusConflict)
	case err != nil:
		http.Error(w, "Reference not saved; binding storage is unavailable", http.StatusConflict)
	default:
		http.Redirect(w, r, stackHref(addressed(r))+"#variables", http.StatusSeeOther)
	}
}
