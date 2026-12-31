package web

import (
	"cmp"
	"net/http"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/target"
)

// pageData is what every page has for the parts around it. Only head makes one.
type pageData struct {
	Page          string
	ParentHref    string // list page Esc returns to; rendered as <main data-parent-href>
	RuntimeEngine string
	EngineState   engineState
	Target        target.Identity
	CSRF          string
	// Shown is, on a page of one stack, its "host/name" and ID.
	Shown       string
	User        string
	AuthEnabled bool
	// SSO is set where people can sign in through a provider, and Person where
	// one did to see this page.
	SSO, Person bool
	// File is what the settings file names, which cannot be changed here.
	File *settingsfile.File
	// Scope is the host filter of the filtered pages (see host_scope.go).
	Scope hostScope
	may
}

// engineState is this machine's engine as the header shows it.
type engineState struct{ Tone, Label, Why string }

// head is the common data of a page, for the person who asked for it. The menu
// marks the entry that page names.
func (h *Handler) head(r *http.Request, page string) pageData {
	// The engine and its socket are the host's: a held person is told of neither.
	state := engineState{Tone: "ok"}
	if !auth.Held(r.Context()) {
		state = h.ownEngineState(r.Context())
	}
	d := pageData{
		Page: page, RuntimeEngine: cmp.Or(h.Engine, "docker"), EngineState: state, Target: h.Agent.Dill().TargetIdentity(),
		CSRF: h.Auth.CSRFFor(r), User: h.Auth.User(r), AuthEnabled: h.Auth.Enabled(),
		SSO: h.Auth.OIDCEnabled(), Person: h.Auth.Person(r) != "", may: mayOf(r), File: h.File,
	}
	if s, known := h.scopeOf(r); known {
		d.Scope = s
	}
	return d
}

// showing is the head of the page of the stack id, addressed as at.
func (d pageData) showing(at string, id store.StackID) pageData {
	d.Shown = at + " " + string(id)
	return d
}

// under is the head of a page below another, which Esc returns to.
func (d pageData) under(parent string) pageData {
	d.ParentHref = parent
	return d
}
