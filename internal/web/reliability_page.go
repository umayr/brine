package web

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// Settings, Reliability, and a stack's own choice on its Details. An owner's
// browser session sets both.

// EnableReliability is startup-only: waits names the services of a stack that
// wait for storage, and since when.
func (h *Handler) EnableReliability(waits func(*store.Stack) ([]string, time.Time)) {
	h.storageWaits = waits
}

// markWaiting marks the containers of a stack that wait for storage.
func (h *Handler) markWaiting(st *store.Stack, list []engine.ContainerInfo) []engine.ContainerInfo {
	if h.storageWaits == nil {
		return list
	}
	waits, _ := h.storageWaits(st)
	if len(waits) == 0 {
		return list
	}
	list = slices.Clone(list)
	for i, c := range list {
		if c.Stack == st.Name && c.HoldsStorage && c.State != "running" && slices.Contains(waits, serviceOf(c, st.Name)) {
			list[i].WaitsForStorage = true
		}
	}
	return list
}

type reliabilitySettingsData struct {
	pageData
	BrowserSession, On, Available bool
	webhooks.Reliability
	MaxMinutes, MaxTries int
	// Without are the hosts whose agent is too old for it.
	Without []string
}

func (h *Handler) settingsReliability(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	d := &reliabilitySettingsData{pageData: pageData{Page: "settings"}, BrowserSession: auth.CookieAuthenticated(r), On: h.webhooks != nil,
		MaxMinutes: webhooks.MaxReliabilityMinutes, MaxTries: webhooks.MaxReliabilityTries}
	if d.On {
		var err error
		d.Reliability, err = h.webhooks.Reliability(r.Context())
		d.Available = err == nil
	}
	directory := h.hostDirectory(r.Context())
	for _, host := range h.registryHosts(r.Context()) {
		if known, ok := directory.Get(host.ID); ok && known.Description != nil && !hasFeature(known.Description, agentapi.Feature_FEATURE_STORAGE) {
			d.Without = append(d.Without, host.Name)
		}
	}
	h.render(w, r, "settings/reliability.html", d)
}

func (h *Handler) reliabilitySave(w http.ResponseWriter, r *http.Request) {
	done, ok := h.credentialForm(w, r, "Sign in with a browser session to change these settings.")
	if !ok {
		return
	}
	defer done()
	if h.webhooks == nil {
		http.Error(w, "Webhooks are not enabled in the server configuration.", http.StatusForbidden)
		return
	}
	number := func(name string) int { n, _ := strconv.Atoi(r.PostForm.Get(name)); return n }
	err := h.webhooks.SetReliability(r.Context(), webhooks.Reliability{
		StartHeld: r.PostForm.Get("start_held") == "on", AlertMinutes: number("alert_minutes"),
		Restart: r.PostForm.Get("restart") == "on", Minutes: number("minutes"), Tries: number("tries"),
	})
	if err != nil {
		audit.Failed(w)
		h.renderAlert(w, "error", reliabilityProblem(err))
		return
	}
	h.renderAlert(w, "success", "Saved.")
}

func reliabilityProblem(err error) string {
	if err == webhooks.ErrInvalid {
		return "Minutes go from 1 to 1440 and tries from 1 to 10. Nothing was changed."
	}
	return "The settings could not be saved. Nothing was changed."
}

// stackReliability is what a stack's Details say of it.
type stackReliability struct {
	Stack string
	Off   string // why it cannot be told or set
	All   webhooks.Reliability
	Own   webhooks.StackReliability
	Error string
	Saved bool
	may
	// Waits are the services that wait for storage, since Since.
	Waits []string
	Since time.Time
	// CanHold offers to recreate the stack so that it waits for its storage.
	CanHold bool
}

func (v stackReliability) Now() webhooks.Reliability { return v.All.Over(v.Own) }

// Choice is a select's value for one of the stack's own choices.
func (v stackReliability) Choice(own *bool) string {
	if own == nil {
		return ""
	}
	return onOff(*own)
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func (v stackReliability) OnOff(on bool) string { return onOff(on) }

func (h *Handler) stackReliabilityOf(ctx context.Context, st *store.Stack) stackReliability {
	v := stackReliability{Stack: st.Name, may: mayOfContext(ctx)}
	if h.webhooks == nil {
		v.Off = "Brine starts and restarts nothing by itself: it is not started with --webhooks-enabled."
		return v
	}
	var err, ownErr error
	v.All, err = h.webhooks.Reliability(ctx)
	v.Own, ownErr = h.webhooks.StackReliability(ctx, webhooks.StackID(st.Name, st.CreatedAt))
	if err != nil || ownErr != nil {
		v.Off = "The setting cannot be read, so Brine starts and restarts nothing by itself."
		return v
	}
	if does, said := h.checksStorage(ctx, st); said && !does {
		v.Off = "Not supported: the agent on this stack's host is older, or may not deploy."
	}
	if h.storageWaits != nil {
		v.Waits, v.Since = h.storageWaits(st)
	}
	return v
}

// expectsStorage reports whether a stack's files name a storage marker.
func (h *Handler) expectsStorage(st *store.Stack) bool {
	files, err := h.store.Files(st.Name)
	return err == nil && slices.ContainsFunc(files, func(name string) bool {
		text, err := h.store.ReadFile(st.Name, name)
		return err == nil && strings.Contains(text, "StorageMarker")
	})
}

// holdable reports whether recreating the stack would have it wait for storage:
// its files expect some, its host can hold it back, and none of its containers
// is held yet.
func (h *Handler) holdable(ctx context.Context, st *store.Stack, containers []engine.ContainerInfo) bool {
	does, _ := h.checksStorage(ctx, st)
	return does && len(containers) > 0 && !slices.ContainsFunc(containers, func(c engine.ContainerInfo) bool { return c.HoldsStorage }) && h.expectsStorage(st)
}

// checksStorage is whether the agent on the stack's host does, if it has said.
func (h *Handler) checksStorage(ctx context.Context, st *store.Stack) (does, said bool) {
	host, ok := h.deploys.Host(st)
	if !ok {
		return false, false
	}
	known, ok := h.hostDirectory(ctx).Get(host)
	return hasFeature(known.Description, agentapi.Feature_FEATURE_STORAGE), ok && known.Description != nil
}

func (h *Handler) saveStackReliability(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if r.ParseForm() != nil {
		http.Error(w, "Invalid form data. Nothing was changed.", http.StatusBadRequest)
		return
	}
	st, r, release, ok := h.ownerChange(w, r)
	if !ok {
		return
	}
	defer release()
	made, ok := h.changing(w, r, st.Name)
	if !ok {
		return
	}
	defer made()
	own, valid := stackReliabilityForm(r.PostForm)
	problem := "Webhooks are not enabled in the server configuration. Nothing was changed."
	switch {
	case !valid:
		problem = reliabilityProblem(webhooks.ErrInvalid)
	case h.webhooks != nil:
		problem = ""
		if err := h.webhooks.SetStackReliability(r.Context(), webhooks.StackID(st.Name, st.CreatedAt), own); err != nil {
			problem = reliabilityProblem(err)
		}
	}
	if problem != "" {
		audit.Failed(w)
	}
	v := h.stackReliabilityOf(r.Context(), st)
	v.Error, v.Saved = problem, problem == ""
	h.renderPartial(w, r, "stack-reliability", v)
}

// stackReliabilityForm reads a stack's own choice. An empty field follows the
// setting for all stacks.
func stackReliabilityForm(f url.Values) (out webhooks.StackReliability, ok bool) {
	ok = true
	choice := func(name string) *bool {
		switch f.Get(name) {
		case "":
			return nil
		case "on", "off":
			on := f.Get(name) == "on"
			return &on
		}
		ok = false
		return nil
	}
	number := func(name string) int {
		if f.Get(name) == "" {
			return 0
		}
		n, err := strconv.Atoi(f.Get(name))
		if err != nil || n < 1 {
			ok = false
		}
		return n
	}
	out = webhooks.StackReliability{StartHeld: choice("start_held"), Restart: choice("restart"), Minutes: number("minutes"), Tries: number("tries")}
	return out, ok
}

func (h *Handler) mountReliability(r chi.Router) {
	r.Get("/settings/reliability", h.settingsReliability)
	r.Post("/settings/reliability", h.reliabilitySave)
	r.Post("/web/stacks/{name}/reliability", h.saveStackReliability)
}
