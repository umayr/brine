package web

// Settings → Backup keeps named destinations for the restic and rclone blocks
// of a recipe. Choosing one on a stack's Backups tab sets ordinary stack
// variables and secret bindings; nothing else passes it to the stack, and
// changing the destination later changes no stack.

import (
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/destinations"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secretproviders"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/store"
)

// EnableDestinations is startup-only.
func (h *Handler) EnableDestinations(s *destinations.Store) { h.destinations = s }

// credentialRows is how many further credentials a restic destination's form
// takes.
const credentialRows = 4

func (h *Handler) secretConnections() []secretproviders.Connection {
	if h.secrets == nil || h.secrets.Providers == nil {
		return nil
	}
	return h.secrets.Providers.ManagedConnections()
}

func connectionKind(c secretproviders.Connection) secrets.Kind {
	if c.Kind == "Vault KV v2" {
		return secrets.KindVault
	}
	return secrets.KindInfisical
}

// credentialFrom is a credential as a page says it.
func credentialFrom(c destinations.Credential) string {
	b := c.Binding()
	if b == nil {
		return "typed on each stack"
	}
	return b.Connection + " · " + bindingReference(*b)
}

type destinationSecret struct{ Name, From string }

type destinationView struct {
	destinations.Destination
	Secrets []destinationSecret
	// Stacks chose it.
	Stacks []string
	// Form is what a form for it starts from.
	Form destinationForm
}

type destinationForm struct {
	Destination destinations.Destination
	Connections []secretproviders.Connection
	// Rows are the program's own credential and the further ones.
	Rows []destinations.Credential
	ID   string
}

func (h *Handler) destinationForm(id string, d destinations.Destination) destinationForm {
	f := destinationForm{Destination: d, Connections: h.secretConnections(), ID: id, Rows: make([]destinations.Credential, max(1+credentialRows, len(d.Credentials)))}
	copy(f.Rows, d.Credentials)
	return f
}

func viewDestination(d destinations.Destination) destinationView {
	v := destinationView{Destination: d}
	for _, c := range d.Credentials {
		v.Secrets = append(v.Secrets, destinationSecret{destinations.SecretName(d.Kind, c.Variable), credentialFrom(c)})
	}
	return v
}

type destinationsData struct {
	BrowserSession, Unavailable bool
	// UsesUnknown means some stack's variables could not be read.
	UsesUnknown bool
	List        []destinationView
	Add         destinationForm
}

// stackVariablesOf is the stack's own variables, not the shared ones.
func (h *Handler) stackVariablesOf(stack string) (map[string]string, error) {
	if h.variableModeDisabled() || h.agent.Dill().Variables == nil {
		return nil, errors.New("variables unavailable")
	}
	_, local, err := h.agent.Dill().Variables.Snapshot(stack)
	return local, err
}

// destinationUses says which stacks chose each destination, and whether that
// could not be read of some.
func (h *Handler) destinationUses() (map[string][]string, bool) {
	stacks, err := h.store.List()
	broken, brokenErr := h.store.Unreadable()
	unknown := err != nil || brokenErr != nil || len(broken) > 0
	uses := map[string][]string{}
	for _, st := range stacks {
		vars, err := h.stackVariablesOf(st.Name)
		if err != nil {
			unknown = true
		} else if name := vars[destinations.VarName]; name != "" {
			uses[name] = append(uses[name], st.Name)
		}
	}
	for _, names := range uses {
		slices.Sort(names)
	}
	return uses, unknown
}

func (h *Handler) destinationsPanel(r *http.Request) *destinationsData {
	if h.destinations == nil {
		return nil
	}
	d := &destinationsData{BrowserSession: auth.CookieAuthenticated(r), Add: h.destinationForm("new", destinations.Destination{Kind: destinations.Restic, Keep: 7, ReadDays: 7})}
	list, err := h.destinations.List()
	if err != nil {
		d.Unavailable = true
		return d
	}
	uses, unknown := h.destinationUses()
	d.UsesUnknown = unknown
	for i, item := range list {
		v := viewDestination(item)
		v.Stacks, v.Form = uses[item.Name], h.destinationForm(strconv.Itoa(i), item)
		d.List = append(d.List, v)
	}
	return d
}

func (h *Handler) destinationChange(w http.ResponseWriter, r *http.Request) (func(), bool) {
	if h.destinations == nil {
		http.Error(w, "Backup destinations are not available.", http.StatusForbidden)
		return nil, false
	}
	return h.credentialForm(w, r, "Sign in with a browser session to manage backup destinations.")
}

func (h *Handler) destinationChanged(w http.ResponseWriter, err error) {
	if err != nil {
		// Every error here is a fixed sentence: none repeats what was typed.
		h.renderAlert(w, "error", sentence(err.Error())+".")
		return
	}
	w.Header().Set("HX-Redirect", "/settings/backup")
}

// destinationFromForm reads the form of one destination.
func (h *Handler) destinationFromForm(r *http.Request) (destinations.Destination, error) {
	f := r.PostForm
	d := destinations.Destination{Name: strings.TrimSpace(f.Get("name")), Kind: f.Get("kind"), Address: strings.TrimSpace(f.Get("address"))}
	d.Keep, _ = strconv.Atoi(f.Get("keep"))
	d.ReadDays, _ = strconv.Atoi(f.Get("read_days"))
	variables, ids, paths, keys, versions := f["variable"], f["connection"], f["path"], f["key"], f["version"]
	n := len(ids)
	if n == 0 || len(variables) != n || len(paths) != n || len(keys) != n || len(versions) != n {
		return d, errors.New("the form is incomplete")
	}
	connections := h.secretConnections()
	for i := range n {
		c := destinations.Credential{Variable: strings.TrimSpace(variables[i]), Connection: ids[i]}
		path, key := strings.TrimSpace(paths[i]), strings.TrimSpace(keys[i])
		// A further credential is one that has a variable or a reference.
		if i > 0 && c.Variable == "" && c.Connection == "" && path == "" && key == "" {
			continue
		}
		if c.Connection != "" {
			at := slices.IndexFunc(connections, func(k secretproviders.Connection) bool { return k.ID == c.Connection })
			if at < 0 {
				return d, errors.New("that secret connection is not configured")
			}
			c.Kind, c.Key = connectionKind(connections[at]), key
			if c.Kind == secrets.KindVault {
				c.Path = path
			} else {
				c.Folder = path
			}
			if v := strings.TrimSpace(versions[i]); v != "" {
				version, err := strconv.ParseUint(v, 10, 64)
				if err != nil {
					return d, errors.New("a version is a number")
				}
				c.Version = version
			}
		} else if path != "" || key != "" {
			return d, errors.New("choose the connection of each secret reference")
		}
		d.Credentials = append(d.Credentials, c)
	}
	return d, nil
}

func (h *Handler) destinationSave(w http.ResponseWriter, r *http.Request) {
	done, ok := h.destinationChange(w, r)
	if !ok {
		return
	}
	defer done()
	d, err := h.destinationFromForm(r)
	if err == nil {
		err = h.destinations.Save(d)
	}
	h.destinationChanged(w, err)
}

func (h *Handler) destinationDelete(w http.ResponseWriter, r *http.Request) {
	done, ok := h.destinationChange(w, r)
	if !ok {
		return
	}
	defer done()
	h.destinationChanged(w, h.destinations.Delete(r.PostForm.Get("name")))
}

// ---------------------------------------------------------------- stack

type stackDestination struct {
	Stack   string
	Options []destinationView
	// Chosen is what the stack's variables name, and Differs how the stack is
	// no longer what choosing it would make it.
	Chosen, Differs string
	Values          map[string]string
	Unavailable     string
}

func (h *Handler) stackDestination(stack string) *stackDestination {
	if h.destinations == nil {
		return nil
	}
	d := &stackDestination{Stack: stack}
	list, err := h.destinations.List()
	vars, varsErr := h.stackVariablesOf(stack)
	if err != nil || varsErr != nil {
		d.Unavailable = "The destinations or the stack's variables cannot be read, so nothing is known about what is chosen."
		return d
	}
	for _, item := range list {
		d.Options = append(d.Options, viewDestination(item))
	}
	d.Chosen = vars[destinations.VarName]
	if d.Chosen == "" {
		return d
	}
	d.Values = map[string]string{}
	for _, name := range destinations.Variables {
		d.Values[name] = vars[name]
	}
	i := slices.IndexFunc(list, func(item destinations.Destination) bool { return item.Name == d.Chosen })
	switch {
	case i < 0:
		d.Differs = "The destination " + d.Chosen + " is no longer in Settings. The stack keeps what it was given."
	case !maps.Equal(d.Values, list[i].Values()) || !h.boundAs(stack, list[i]):
		d.Differs = "The stack no longer matches the destination " + d.Chosen + ": one of them changed. Choose it again to take the destination's settings."
	}
	return d
}

// boundAs reports whether the stack's bindings are those the destination has.
func (h *Handler) boundAs(stack string, d destinations.Destination) bool {
	var bound map[string]secretfiles.Binding
	if h.secrets != nil {
		snapshot, err := h.secrets.Store.Load(stack)
		if err != nil {
			return false
		}
		bound = snapshot.Bindings
	}
	for _, c := range d.Credentials {
		if want := c.Binding(); want != nil {
			have := bound[destinations.SecretName(d.Kind, c.Variable)]
			have.Actor, have.UpdatedAt = want.Actor, want.UpdatedAt
			if have != *want {
				return false
			}
		}
	}
	return true
}

// pickedSecrets are the secret names that the choice recorded in vars asks for.
func pickedSecrets(vars map[string]string) []string {
	if vars[destinations.VarName] == "" {
		return nil
	}
	kind := vars[destinations.VarKind]
	names := []string{destinations.SecretName(kind, "")}
	for _, variable := range strings.Fields(vars[destinations.VarSecrets]) {
		names = append(names, destinations.SecretName(kind, variable))
	}
	return names
}

// chooseDestination gives the stack a destination's variables and secret
// bindings, or with no name takes the earlier choice's away.
func (h *Handler) chooseDestination(w http.ResponseWriter, r *http.Request) {
	stack, r, release, ok := h.ownerChange(w, r)
	if !ok {
		return
	}
	defer release()
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	refuse := func(code int, why string) { h.renderBackups(w, r, stack, code, "", why) }
	if h.destinations == nil || r.ParseForm() != nil {
		refuse(http.StatusBadRequest, "The request could not be read. Nothing was changed.")
		return
	}
	var chosen *destinations.Destination
	if name := r.PostForm.Get("destination"); name != "" {
		d, err := h.destinations.Get(name)
		if err != nil || d == nil {
			refuse(http.StatusConflict, "That destination cannot be read. Nothing was changed.")
			return
		}
		chosen = d
	}
	made, ok := h.changing(w, r, stack.Name)
	if !ok {
		return
	}
	defer made()
	if code, why := h.applyDestination(r, stack, chosen); why != "" {
		refuse(code, why)
		return
	}
	notice := "The stack no longer has a destination. Press Plan to see what that changes."
	if chosen != nil {
		notice = "Variables and secrets set for " + chosen.Name + ". Press Plan to see what they change."
	}
	h.renderBackups(w, r, stack, http.StatusOK, notice, "")
}

func (h *Handler) applyDestination(r *http.Request, stack *store.Stack, chosen *destinations.Destination) (int, string) {
	const unread = "The stack's variables or secret bindings cannot be read. Nothing was changed."
	name := stack.Name
	vars, err := h.stackVariablesOf(name)
	if err != nil {
		return http.StatusServiceUnavailable, unread
	}
	// The names a choice owns: those of the last one and those of this one.
	// A nil binding is none, so that an earlier reference does not stay in use.
	wanted := map[string]*secretfiles.Binding{}
	for _, secret := range pickedSecrets(vars) {
		wanted[secret] = nil
	}
	bind := false
	if chosen != nil {
		connections := h.secretConnections()
		for _, c := range chosen.Credentials {
			b := c.Binding()
			if b != nil {
				bind = true
				if !slices.ContainsFunc(connections, func(k secretproviders.Connection) bool { return k.ID == b.Connection && connectionKind(k) == b.Kind }) {
					return http.StatusConflict, "The destination uses the secret connection " + b.Connection + ", which is not configured. Nothing was changed."
				}
			}
			secret := destinations.SecretName(chosen.Kind, c.Variable)
			// Without an earlier choice, a binding made by hand stays.
			if _, earlier := wanted[secret]; b != nil || earlier {
				wanted[secret] = b
			}
		}
	}
	if why := secretsNameRefused(name); why != "" && bind {
		return http.StatusBadRequest, why + " Nothing was changed."
	}
	var snapshot secretfiles.Snapshot
	if h.secrets != nil && len(wanted) > 0 {
		if snapshot, err = h.secrets.Store.Load(name); err != nil {
			return http.StatusServiceUnavailable, unread
		}
		for secret, b := range wanted {
			if b != nil && snapshot.Bindings[secret].Typed() {
				return http.StatusConflict, "The secret " + secret + " has a typed value. Remove it on the Variables tab first. Nothing was changed."
			}
		}
	}
	const partly = "Only part of the destination could be set. Check the Variables tab, then choose it again."
	var values map[string]string
	if chosen != nil {
		values = chosen.Values()
	}
	for _, variable := range destinations.Variables {
		if err := h.agent.Dill().Variables.SetContext(r.Context(), name, variable, values[variable], chosen == nil, nil); err != nil {
			return http.StatusServiceUnavailable, partly + " " + sentence(err.Error()) + "."
		}
	}
	if h.secrets == nil {
		return http.StatusOK, ""
	}
	revision := snapshot.Revision
	for _, secret := range slices.Sorted(maps.Keys(wanted)) {
		binding := wanted[secret]
		have, bound := snapshot.Bindings[secret]
		if binding == nil && (!bound || have.Typed()) {
			continue
		}
		if err := h.secrets.Store.Set(name, secret, revision, h.auth.User(r), binding); err != nil {
			return http.StatusConflict, partly
		}
		revision++
	}
	return http.StatusOK, ""
}

// reviewDestination is what a plan's review says of the stack's destination, or
// nil when it has none.
func (h *Handler) reviewDestination(stack string) *stackDestination {
	d := h.stackDestination(stack)
	if d == nil || d.Chosen == "" {
		return nil
	}
	return d
}
