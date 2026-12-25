package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secretproviders"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/store"
)

// EnableSecrets is startup-only.
func (h *Handler) EnableSecrets(manager *secretfiles.Manager) {
	h.secrets = manager
}

// usesManagedSecrets is false when managed bindings are not configured.
func (h *Handler) usesManagedSecrets(string) bool { return h.secrets != nil }

type managedSecretRow struct {
	Name, Connection, Reference, Status string
	Declared, Managed                   bool
	// Binding is a managed row's, which its form starts from.
	Binding secretfiles.Binding
	// Typed is a typed value, by whom and when. Retype says why it has to be
	// typed again.
	Typed   bool
	By      string
	At      time.Time
	Retype  string
	Removed bool // Brine's file, to be removed by the next operation
}

type managedSecretsData struct {
	Name, CSRF string
	// Where names the machine whose file status is shown: Brine's own, or the
	// paired host a stack deploys to.
	Where       string
	Revision    int64
	Rows        []managedSecretRow
	Connections []secretproviders.Connection
	// Unavailable means the bindings themselves could not be read.
	Unavailable, DeclaredUnavailable bool
	// NameRefused is why the stack can have no secret files, or "".
	NameRefused string
	// CanType offers the field to type a value in.
	CanType bool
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

func (h *Handler) managedSecrets(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	name := chi.URLParam(r, "name")
	unlock, ok := h.readStack(w, r, name)
	if !ok {
		return
	}
	defer unlock()
	stack, err := h.store.Get(name)
	if err != nil || !h.usesManagedSecrets(name) {
		http.Error(w, "Stack unavailable", http.StatusNotFound)
		return
	}
	h.renderPartial(w, r, "managed-secrets", h.secretsPanel(r, stack, unlock))
}

// secretsPanel is the stack's Secrets panel. The caller holds the stack, and may
// let go of it in read, called once the source is read.
func (h *Handler) secretsPanel(r *http.Request, stack *store.Stack, read func()) managedSecretsData {
	name := stack.Name
	d := managedSecretsData{Name: name, Where: h.machineName(r.Context()), NameRefused: secretsNameRefused(name)}
	if h.auth != nil {
		d.CSRF = h.auth.CSRFFor(r)
	}
	if h.secrets.Providers != nil {
		d.Connections = h.secrets.Providers.ManagedConnections()
	}
	snapshot, err := h.secrets.Store.Load(name)
	if err != nil {
		d.Unavailable = true
		return d
	}
	d.Revision = snapshot.Revision
	// The files are on the stack's host: a paired host, or this machine.
	declared, err := h.declaredSecrets(r.Context(), stack)
	d.DeclaredUnavailable = err != nil
	read()
	if stack.Host != "" {
		d.Where = h.hostName(stack.Host)
	}
	host, deploys := h.deploys.Host(stack)
	if err == nil && deploys {
		h.hostSecretStatus(r.Context(), host, name, declared)
	}
	d.CanType = deploys && d.NameRefused == "" && h.auth != nil && auth.CookieAuthenticated(r)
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
			row.Managed, row.Connection, row.Reference, row.Binding = true, b.Connection, bindingReference(b), b
			continue
		}
		row.Typed, row.By, row.At = true, b.Actor, b.UpdatedAt
		switch {
		case !deploys:
		case b.Target != hostdeploy.SecretTarget(host):
			row.Retype = "Typed for another host. Type it again for " + d.Where + "."
		case !b.Confirmed:
			row.Retype = "Not known whether it was written. Type it again."
		case row.Status != "" && row.Status != "present":
			row.Retype = "Type it again."
		}
	}
	if deploys {
		written, err := h.secrets.Store.Written(name, hostdeploy.SecretTarget(host))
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

// hostSecretStatus fills in the status the stack's host reports for each file.
// A host that is not connected, cannot deploy or does not answer in time leaves
// the status empty, which the page shows as unknown.
func (h *Handler) hostSecretStatus(ctx context.Context, host, stack string, declared []secretfiles.Status) {
	if h.hostDeploy == nil || len(declared) == 0 {
		return
	}
	required := make([]secretfiles.Requirement, len(declared))
	for i, s := range declared {
		required[i] = s.Requirement
	}
	ctx, cancel := context.WithTimeout(ctx, hostSecretStatusTimeout)
	defer cancel()
	states, err := h.hostDeploy.SecretStatus(ctx, host, stack, required)
	if err != nil {
		return
	}
	// A file the host did not answer for keeps no status, shown as unknown.
	for i := range declared {
		declared[i].Status = states[declared[i].Name]
	}
}

const hostSecretStatusTimeout = 5 * time.Second

// RewriteSecrets writes the managed secret files of a stack on this machine
// again through Brine's own agent, under the stack's lock, and starts nothing.
func (h *Handler) RewriteSecrets(ctx context.Context, name string) error {
	unlock, err := h.agent.Dill().LockStackContext(ctx, name)
	if err != nil {
		return err
	}
	defer unlock()
	stack, err := h.store.Get(name)
	if err != nil {
		return err
	}
	host, deploys := h.deploys.Host(stack)
	if !deploys || host != hostdeploy.LocalHost {
		return hostdeploy.ErrNotDeployable
	}
	vars, err := h.deploys.Variables(name)
	if err != nil {
		return err
	}
	src, err := h.deploys.Source(ctx, stack, nil)
	if err != nil {
		return err
	}
	return h.hostDeploy.RewriteSecrets(ctx, hostdeploy.PlanInput{Stack: name, Host: host, Entrypoint: stack.EffectiveEntrypoint(), Variables: vars, Source: src})
}

// declaredSecrets asks the stack's host, Brine's own agent for a stack on this
// machine, which secret files the current source needs. A status is reported
// only when Dill reports one there; otherwise it stays empty (unknown).
func (h *Handler) declaredSecrets(ctx context.Context, stack *store.Stack) ([]secretfiles.Status, error) {
	host, deploys := h.deploys.Host(stack)
	if !deploys {
		return nil, secretfiles.ErrUnavailable
	}
	vars, err := h.deploys.Variables(stack.Name)
	if err != nil {
		return nil, err
	}
	src, err := h.deploys.Source(ctx, stack, nil)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, hostSecretStatusTimeout)
	defer cancel()
	required, err := h.hostDeploy.Requirements(ctx, hostdeploy.PlanInput{Stack: stack.Name, Host: host, Entrypoint: stack.EffectiveEntrypoint(), Variables: vars, Source: src})
	if err != nil {
		return nil, err
	}
	out := make([]secretfiles.Status, len(required))
	for i, r := range required {
		out[i].Requirement = r
	}
	return out, nil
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

func (h *Handler) saveManagedSecret(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.secrets == nil || h.auth == nil || !auth.CookieAuthenticated(r) {
		http.Error(w, "Browser authentication required", http.StatusForbidden)
		return
	}
	name := chi.URLParam(r, "name")
	unlock, ok := h.admitStack(w, r, name)
	if !ok {
		return
	}
	defer unlock()
	if _, err := h.store.Get(name); err != nil {
		http.Error(w, "Stack unavailable", http.StatusNotFound)
		return
	}
	if !h.usesManagedSecrets(name) {
		http.Error(w, "Managed secrets are not available", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if r.URL.RawQuery != "" || r.ParseForm() != nil {
		http.Error(w, "Invalid reference", http.StatusBadRequest)
		return
	}
	allowed := map[string]bool{"_csrf": true, "revision": true, "action": true, "name": true, "connection": true, "vaultPath": true, "property": true, "folder": true, "key": true, "version": true}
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
		if h.secrets.Providers != nil {
			connections = h.secrets.Providers.ManagedConnections()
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
	ctx, release, ok := h.auth.SubmissionLease(r)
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
	made, ok := h.changing(w, r, name)
	if !ok {
		return
	}
	defer made()
	switch err := h.secrets.Store.Set(name, form.Get("name"), revision, h.auth.User(r), binding); {
	case errors.Is(err, secretfiles.ErrTyped):
		http.Error(w, "That secret has a typed value. Remove it first.", http.StatusConflict)
	case errors.Is(err, secretfiles.ErrBadBinding):
		http.Error(w, "Invalid reference. Secret names use lowercase letters, digits and hyphens, starting with a letter.", http.StatusBadRequest)
	case errors.Is(err, secretfiles.ErrRevision), errors.Is(err, secretfiles.ErrNoSuchEntry):
		http.Error(w, "Bindings changed; reload before saving", http.StatusConflict)
	case err != nil:
		http.Error(w, "Reference not saved; binding storage is unavailable", http.StatusConflict)
	default:
		http.Redirect(w, r, "/stacks/"+name+"#variables", http.StatusSeeOther)
	}
}
