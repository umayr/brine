package web

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/updates"
)

// updatePages are the checks for newer images, a stack's rule for them, and how
// Brine watches that a stack works.
type updatePages struct{ *Handler }

func (h *updatePages) routes(r router) {
	// A check asks a registry for each service, one after the other.
	r.long.Post("/web/stacks/{host}/{name}/updates", h.stackUpdates)
	r.long.Post("/api/stacks/{host}/{name}/updates", h.StackUpdates)
	r.short.Get("/api/stacks/{host}/{name}/updates", h.StackUpdates)
	r.short.Post("/web/stacks/{host}/{name}/version", h.stackVersion)
	r.short.Get("/settings/updates", h.settingsUpdates)
	r.short.Post("/settings/updates", h.saveUpdates)
	r.Post("/web/stacks/{host}/{name}/update-rule", h.stackUpdateRule)
	r.Post("/web/stacks/{host}/{name}/update-rule/off", h.stackUpdateRuleOff)
	r.Get("/api/stacks/{host}/{name}/update-rule", h.updateRuleAPI)
	r.Put("/api/stacks/{host}/{name}/update-rule", h.updateRuleAPI)
	r.Delete("/api/stacks/{host}/{name}/update-rule", h.updateRuleAPI)
	r.Get("/settings/reliability", h.settingsReliability)
	r.Post("/settings/reliability", h.reliabilitySave)
	r.Post("/settings/foundations", h.foundationsSave)
	r.Post("/settings/foundations/move", h.foundationsMove)
	r.Get("/api/foundations", h.foundationsAPI)
	r.Put("/api/foundations", h.foundationsAPI)
	r.Post("/settings/limits", h.limitsSave)
	r.Post("/settings/time-zone", h.timeZoneSave)
	r.Post("/web/stacks/{host}/{name}/reliability", h.saveStackReliability)
}

// Whether a newer image exists. The checker (internal/updates) asks each
// stack's host; the pages, the API and /metrics show what it last answered.
// Acting on it is the Update review that exists already.

// ---------------------------------------------------------------- what is shown

// updateView is what the stack page says.
type updateView struct {
	Ref   string `json:"-"`
	Stack string `json:"-"`
	// MayCheck is whether to offer checking again, which a viewer may not.
	MayCheck bool `json:"-"`
	// MayChange is whether to offer editing the recipe, which is an owner's.
	MayChange bool `json:"-"`
	// Enabled is whether checks run in the background.
	Enabled bool `json:"enabled"`
	// Known is false until the stack's current deploy has been checked.
	Known    bool              `json:"known"`
	Checked  *time.Time        `json:"checked_at,omitempty"`
	Note     string            `json:"note,omitempty"`
	Services []updates.Service `json:"services"`
	// Current is set when a service was found to run what the registry has.
	Current bool `json:"-"`
	// Available names the services with an update.
	Available []string `json:"-"`
	// Newer names the services whose tag has a later version.
	Newer   []string          `json:"-"`
	Pinned  []updates.Service `json:"-"`
	Unclear []updates.Service `json:"-"`
}

func (h *updatePages) updateViewOf(st *store.Stack) *updateView {
	c := h.Deploys.Updates()
	if c == nil {
		return nil
	}
	v := &updateView{Stack: st.Name, Ref: h.at(st), Enabled: c.Enabled(), Services: []updates.Service{}}
	if err := c.Err(); err != nil {
		v.Note = sentence(err.Error()) + "."
		return v
	}
	r, ok := h.Deploys.CheckedUpdates(st)
	if !ok {
		return v
	}
	v.Known, v.Checked, v.Note = r.Note == "", r.Asked(), r.Note
	for _, s := range r.Services {
		s.ImageID = ""
		if s.Versions != nil {
			s.Versions.Source = releaseNotes(s.Versions.Source)
			s.Versions.Past = nil // only the rule's to read
			if len(s.Versions.Newer) > 0 {
				v.Newer = append(v.Newer, s.Service)
			}
		}
		v.Services = append(v.Services, s)
		switch s.State {
		case updates.Current:
			v.Current = true
		case updates.Available:
			v.Available = append(v.Available, s.Service)
		case updates.PinOutdated:
			v.Pinned = append(v.Pinned, s)
		case updates.CannotTell:
			v.Unclear = append(v.Unclear, s)
		}
	}
	return v
}

// Found names the services with something newer, once each.
func (v *updateView) Found() []string {
	out := slices.Concat(v.Available, v.Newer)
	for _, s := range v.Pinned {
		out = append(out, s.Service)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// shownUpdates is updateViewOf for a stack that has been deployed, else nil:
// there is nothing to say of one that never was.
func (h *updatePages) shownUpdates(st *store.Stack) *updateView {
	if h.Deploys.Updates() == nil {
		return nil
	}
	if d, err := h.Deploys.DeployedImages(st); err != nil || d.ID == "" {
		return nil
	}
	return h.updateViewOf(st)
}

// updatesFor is shownUpdates for an owner's browser session, which alone is
// shown them, else nil.
func (h *updatePages) updatesFor(r *http.Request, st *store.Stack) *updateView {
	if !auth.IsOwner(r) || !auth.CookieAuthenticated(r) {
		return nil
	}
	v := h.shownUpdates(st)
	if v != nil {
		v.MayCheck, v.MayChange = mayOf(r).CanRun(), mayOf(r).CanOwn()
	}
	return v
}

// updateCounts are how many of the stack's services have an update, and a tag
// past their pinned digest, for the list.
func (h *updatePages) updateCounts(st *store.Stack) (available, pinned int) {
	r, _ := h.Deploys.CheckedUpdates(st)
	return r.Count(updates.Available), r.Count(updates.PinOutdated)
}

// updateRequest admits an account and reads the stack. The role table says
// which may read what was found and which may ask again.
func (h *updatePages) updateRequest(w http.ResponseWriter, r *http.Request) (*store.Stack, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if h.Deploys.Updates() == nil {
		http.NotFound(w, r)
		return nil, false
	}
	if !auth.IsAccount(r) {
		http.Error(w, "Sign in to see or check for updates", http.StatusForbidden)
		return nil, false
	}
	st, err := h.stackNamed(r)
	if errors.Is(err, store.ErrStackNotFound) {
		http.Error(w, "Stack not found", http.StatusNotFound)
		return nil, false
	}
	if err != nil {
		http.Error(w, "Stack metadata unavailable", http.StatusInternalServerError)
		return nil, false
	}
	return st, true
}

// checkNow checks one stack while the request waits.
func (h *updatePages) checkNow(r *http.Request, st *store.Stack) error {
	audit.Repeats(r.Context())
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Minute)
	defer cancel()
	err := h.Deploys.CheckUpdates(ctx, st)
	if err != nil {
		log.Printf("update check of %s: %v", st.Name, err)
	}
	return err
}

// StackUpdates answers GET /api/stacks/{host}/{name}/updates, and POST .../check.
func (h *updatePages) StackUpdates(w http.ResponseWriter, r *http.Request) {
	st, ok := h.updateRequest(w, r)
	if !ok {
		return
	}
	if r.Method == http.MethodPost && h.checkNow(r, st) != nil {
		http.Error(w, "The check could not be saved", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(h.updateViewOf(st))
}

func (h *updatePages) stackUpdates(w http.ResponseWriter, r *http.Request) {
	st, ok := h.updateRequest(w, r)
	if !ok {
		return
	}
	failed := r.Method == http.MethodPost && h.checkNow(r, st) != nil
	v := h.updateViewOf(st)
	if failed {
		v.Note = "The check could not be saved."
	}
	v.MayCheck = true // the route is a deployer's
	h.render(w, "stack-updates-check", v)
}
