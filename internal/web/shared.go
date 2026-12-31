package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
)

// renderAlert writes what an action did, for an HTMX swap target: an error as
// an alert, anything else as a line or a waiting alert.
func (h *Handler) renderAlert(w http.ResponseWriter, alertType, msg string) {
	if alertType == "error" {
		audit.Failed(w)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	level := "waiting"
	switch alertType {
	case "success":
		level = "done"
	case "error":
		level = "wrong"
	case "warning": // what happened could not be confirmed
		level = "unknown"
	}
	fmt.Fprintf(w, `%s<p class="ui-alert-text ui-alert-raw">%s</p></div>`, alertStart(level), htmlEscape(msg))
}

// alertStart opens an alert written without a template, as ui/alert-open does.
func alertStart(level string) string {
	return `<div class="ui-alert ui-alert-` + level + `"><span class="ui-mark ui-mark-` + level + `" role="img" aria-label="` + levelName(level) + `"></span>`
}

func htmlEscape(s string) string {
	replacer := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&#34;",
	)
	return replacer.Replace(s)
}

// changing records the person as one who changed what a plan of the stack reads,
// every stack's when name is "". It is called before the change, which is not
// made when that fails, and what it returns once the change is made, so that a
// plan which read what was there before does not count it as deployed.
func (h *Handler) changing(w http.ResponseWriter, r *http.Request, id store.StackID) (made func(), ok bool) {
	if !h.stillEdits(w, r, id) {
		return nil, false
	}
	by := auth.By(r.Context())
	record := func() error {
		if id == "" {
			return h.Stacks.RecordGlobalChange(by)
		}
		return h.Stacks.RecordChange(id, by)
	}
	if err := record(); err != nil {
		h.renderAlert(w, "error", "Who is changing the stack could not be saved, so nothing was changed")
		return nil, false
	}
	return func() {
		if err := record(); err != nil {
			log.Print("Who changed a stack could not be saved again after the change")
		}
	}, true
}

// notStillEditing is what a save says that an Edit line admitted and no longer
// does.
const notStillEditing = "Not saved: your access to this stack changed."

var errNotStillEditing = errors.New(notStillEditing)

// stillEdits answers a request that only an Edit line admitted and that may not
// change the stack any more. Nothing was changed.
func (h *Handler) stillEdits(w http.ResponseWriter, r *http.Request, id store.StackID) bool {
	if h.Auth.StillEdits(r, id) {
		return true
	}
	audit.Failed(w)
	// The editor shows a notice in place; a form of secrets keeps what was typed
	// only when the answer is a refusal, as does a form without htmx.
	if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Target") != "stack-secrets-body" {
		h.renderAlert(w, "error", notStillEditing)
	} else {
		http.Error(w, notStillEditing, http.StatusForbidden)
	}
	return false
}

// saving is changing for a save of a workspace stack's files, of which it keeps
// the versions before and after.
func (h *Handler) saving(w http.ResponseWriter, r *http.Request, id store.StackID) (made func(), ok bool) {
	changed, ok := h.changing(w, r, id)
	if !ok {
		return nil, false
	}
	saved := h.Versions.Saving(r.Context(), id, auth.By(r.Context()), howOf(r))
	// Saving waited for the history, so it is asked again.
	if !h.stillEdits(w, r, id) {
		return nil, false
	}
	return func() { changed(); saved() }, true
}

// created keeps the first version of a stack that r made.
func (h *Handler) created(r *http.Request, id store.StackID) {
	h.Versions.Saved(r.Context(), id, auth.By(r.Context()), howOf(r))
}

func howOf(r *http.Request) history.How {
	if _, token, _ := auth.Who(r.Context()); token {
		return history.API
	}
	return history.Browser
}

// stackAt is the ID of the stack the address names. It answers the request when
// no stack can be told.
func (h *Handler) stackAt(w http.ResponseWriter, r *http.Request) (store.StackID, bool) {
	id, status, why := h.lookUp(r)
	if why != "" {
		http.Error(w, why, status)
	}
	return id, why == ""
}

// alertStackAt is stackAt for a request whose answer the page shows as a notice.
func (h *Handler) alertStackAt(w http.ResponseWriter, r *http.Request) (store.StackID, bool) {
	id, _, why := h.lookUp(r)
	if why != "" {
		h.renderAlert(w, "error", why)
	}
	return id, why == ""
}

func (h *Handler) lookUp(r *http.Request) (id store.StackID, status int, why string) {
	stack, err := h.stackNamed(r)
	switch {
	case err == nil:
		return stack.ID, 0, ""
	case errors.Is(err, store.ErrStackNotFound) || store.ValidateStackName(chi.URLParam(r, "name")) != nil:
		return "", http.StatusNotFound, "Stack not found"
	}
	return "", http.StatusInternalServerError, "Stack metadata unavailable"
}

func (h *Handler) isGitStack(id store.StackID) bool {
	stack, err := h.Stacks.Get(id)
	return err == nil && stack.Git != nil
}

// hostName is how the pages name a stack's host. One that was revoked has no
// name left, and its ID says nothing to a person.
func (h *Handler) hostName(id string) string {
	if id == hostdeploy.LocalHost {
		return h.machineName(context.Background())
	}
	if h.fleet != nil {
		if name, ok := h.hostNames(context.Background())[id]; ok {
			return name
		}
		return "its removed host"
	}
	return id
}

// hostNamer is hostName for a request that names many: the names are read once,
// by the first that needs them, and not for each record.
func (h *Handler) hostNamer() func(id string) string {
	var names map[string]string
	return func(id string) string {
		if h.fleet == nil && id != hostdeploy.LocalHost {
			return id
		}
		if names == nil {
			names = h.hostNames(context.Background())
		}
		if name, ok := names[id]; ok {
			return name
		}
		return "its removed host"
	}
}

// HostName returns the display name of a paired host.
func (h *Handler) HostName(id string) string { return h.hostName(id) }

// PairedHost is a paired host's name, and whether it is still paired.
func (h *Handler) PairedHost(id string) (string, bool) {
	if h.fleet == nil {
		return "", false
	}
	host, ok := h.fleet.dir.Get(id)
	return host.Name, ok
}

func (h *Handler) csrf(r *http.Request) string {
	return h.Auth.CSRFFor(r)
}

// hostAccess lets only a signed-in account in, whose role the route already
// checked. Changes also need the browser session that passed the CSRF check; the
// same people who may run a deploy here may run it on the stack's host, and the
// metrics key never reaches these pages.
func (h *Handler) hostAccess(w http.ResponseWriter, r *http.Request, write bool) (*store.Stack, bool) {
	if !h.hostAdmits(w, r, write) {
		return nil, false
	}
	stack, err := h.stackNamed(r)
	return stack, stackFound(w, err)
}

// hostAdmits is hostAccess before it looks for the stack.
func (h *Handler) hostAdmits(w http.ResponseWriter, r *http.Request, write bool) bool {
	w.Header().Set("Cache-Control", "no-store")
	if !h.Deploys.PairedOn() && !h.Deploys.LocalOn() {
		http.NotFound(w, r)
		return false
	}
	if !auth.Authenticated(r) {
		http.Error(w, "Authentication is required", http.StatusUnauthorized)
		return false
	}
	if !auth.IsAccount(r) || (write && !auth.CookieAuthenticated(r)) {
		http.Error(w, "Only the owner, signed in with a browser session, can use host deploys", http.StatusForbidden)
		return false
	}
	return true
}

// stackFound answers a request whose stack was not found or cannot be read.
func stackFound(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, store.ErrStackNotFound):
		http.Error(w, "Stack not found", http.StatusNotFound)
	default:
		http.Error(w, "Stack metadata unavailable", http.StatusInternalServerError)
	}
	return false
}

// hostsReadAllowed lets only the owner read host pages. They show addresses and
// versions of machines that run Brine's agent.
func (h *Handler) hostsReadAllowed(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	if h.fleet == nil {
		http.NotFound(w, r)
		return false
	}
	return hostsOwner(w, r)
}

// hostDirectory is the paired hosts with Brine's own machine as LocalHost, for
// the pages that show either: a host page, its metrics stream and its history.
func (h *Handler) hostDirectory(ctx context.Context) hosts.Directory {
	d := withLocalHost{h: h, ctx: ctx}
	if h.fleet != nil {
		d.paired = h.fleet.dir
	}
	return d
}

// fleetOn is whether the pages show the paired hosts: only when the owner is
// signed in and at least one is paired. Otherwise they are about this host alone.
func (h *Handler) fleetOn(r *http.Request) bool {
	return h.fleet != nil && auth.IsAccount(r) && len(h.fleet.dir.List()) > 0
}

// ownerChange admits a change of a stack by a browser session, which it holds
// until release.
func (h *Handler) ownerChange(w http.ResponseWriter, r *http.Request) (*store.Stack, *http.Request, func(), bool) {
	stack, ok := h.backups.backupAccess(w, r, true)
	if !ok {
		return nil, r, nil, false
	}
	ctx, release, ok := h.Auth.SubmissionLease(r)
	if !ok {
		http.Error(w, "Browser session changed; sign in again", http.StatusForbidden)
		return nil, r, nil, false
	}
	return stack, r.WithContext(ctx), release, true
}

// credentialForm reads a change to saved credentials, which only the owner's
// browser session may make. The returned function ends the submission.
func (h *Handler) credentialForm(w http.ResponseWriter, r *http.Request, signIn string) (func(), bool) {
	w.Header().Set("Cache-Control", "no-store")
	if !auth.CookieAuthenticated(r) {
		http.Error(w, signIn, http.StatusForbidden)
		return nil, false
	}
	_, release, ok := h.Auth.SubmissionLease(r)
	if !ok {
		http.Error(w, "Session expired", http.StatusForbidden)
		return nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if r.ParseForm() != nil {
		release()
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return nil, false
	}
	return release, true
}

// variableAuthority holds a browser session open while the variables of stack id,
// or the shared ones, are saved, so that signing out stops the write. It is asked
// after the wait for the variables. It is nil for other requests.
func (h *Handler) variableAuthority(r *http.Request, id store.StackID) func(context.Context) (context.Context, func(), error) {
	if !auth.CookieAuthenticated(r) {
		return nil
	}
	return func(context.Context) (context.Context, func(), error) {
		ctx, release, ok := h.Auth.SubmissionLease(r)
		if !ok {
			return nil, nil, errVariableSession
		}
		if !h.Auth.StillEdits(r, id) {
			release()
			return nil, nil, errNotStillEditing
		}
		return ctx, release, nil
	}
}

// readOnly reports whether the stack's files are only shown: its repository is
// read-only and takes no change from Brine.
func (h *Handler) readOnly(st *store.Stack) bool {
	return st.Git != nil && st.Git.ReadOnly && !h.Repos.AllowsChanges(st)
}

func (h *Handler) gitDefaults() gitDefaults {
	s, err := h.Git.Settings.Read()
	return gitDefaults{cmp.Or(s.PollInterval, defaultInterval), s.Submodules, s.SubmoduleHosts, err}
}

// namedImages gives containers that are named by an image ID the reference it
// was deployed as, for the pages to show. What no record names stays as it is.
func (h *Handler) namedImages(host string, list []engine.ContainerInfo) []engine.ContainerInfo {
	out := list
	for i, c := range list {
		if c.Stack == "" || !deploys.BareImage(c.Image) {
			continue
		}
		// Records that cannot be read leave the ID, which is true.
		if ref := h.refsOf(host, c.Stack)[[2]string{deploys.ServiceOf(c, c.Stack), hostdeploy.ShortImageID(c.Image)}]; ref != "" {
			if &out[0] == &list[0] {
				out = slices.Clone(list)
			}
			out[i].Image = ref
		}
	}
	return out
}
