package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// Settings, Reliability, and a stack's own choice on its page. An owner's
// browser session sets both.

type reliabilitySettingsData struct {
	pageData
	Off                       string // why nothing is started by itself
	BrowserSession, Available bool
	webhooks.Reliability
	MaxMinutes, MaxTries int
	// Without are the hosts whose agent has no deploy access.
	Without     []string
	Limits      *limitsData
	Zone        *timeZoneData
	Foundations foundationsView
}

func (h *updatePages) settingsReliability(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	d := &reliabilitySettingsData{pageData: h.head(r, "settings"), BrowserSession: auth.CookieAuthenticated(r),
		MaxMinutes: webhooks.MaxReliabilityMinutes, MaxTries: webhooks.MaxReliabilityTries}
	if h.Webhooks == nil {
		d.Off = h.noWebhooks()
	} else {
		var err error
		d.Reliability, err = h.Webhooks.Reliability(r.Context())
		d.Available = err == nil
	}
	directory := h.hostDirectory(r.Context())
	for _, host := range h.settings.registryHosts(r.Context()) {
		if known, ok := directory.Get(host.ID); ok && known.Description != nil && known.Description.GetAccess() != agentapi.Access_ACCESS_DEPLOY {
			d.Without = append(d.Without, host.Name)
		}
	}
	d.Limits, d.Zone = h.limitsOf(), h.timeZoneOf()
	d.Foundations = h.foundationsOf()
	h.render(w, "settings/reliability.html", d)
}

func (h *updatePages) reliabilitySave(w http.ResponseWriter, r *http.Request) {
	done, ok := h.credentialForm(w, r, "Sign in with a browser session to change these settings.")
	if !ok {
		return
	}
	defer done()
	if h.Webhooks == nil {
		http.Error(w, h.noWebhooks(), http.StatusServiceUnavailable)
		return
	}
	named := map[string][]string{}
	if file := h.File.Reliability; file != (settingsfile.Reliability{}) {
		now, err := h.Webhooks.Reliability(r.Context())
		if err != nil {
			h.renderAlert(w, "error", reliabilityProblem(err))
			return
		}
		if file.StartWhenStorageIsBack != nil {
			named["start_held"] = checkbox(now.StartHeld)
		}
		if file.RestartUnhealthy != nil {
			named["restart"] = checkbox(now.Restart)
		}
		if file.AlertAfter != nil {
			named["alert_minutes"] = []string{strconv.Itoa(now.AlertMinutes)}
		}
		if file.UnhealthyFor != nil {
			named["minutes"] = []string{strconv.Itoa(now.Minutes)}
		}
		if file.Tries != nil {
			named["tries"] = []string{strconv.Itoa(now.Tries)}
		}
	}
	if !byFile(r.PostForm, named) {
		h.renderAlert(w, "error", setByFile)
		return
	}
	number := func(name string) int { n, _ := strconv.Atoi(r.PostForm.Get(name)); return n }
	err := h.Webhooks.SetReliability(r.Context(), webhooks.Reliability{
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

// stackReliability is what a stack's page says of it.
type stackReliability struct {
	Stack string
	Ref   string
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
	// OOB renders the fact to replace the page's.
	OOB bool
	// Level and offLine are of a setting that is Off.
	Level   string
	offLine string
}

// Line is the setting in a few words.
func (v stackReliability) Line() string {
	now := v.Now()
	restarts := "Restarts, " + strconv.Itoa(now.Tries) + " tries"
	if now.Tries == 1 {
		restarts = "Restarts, 1 try"
	}
	switch {
	case v.Off != "":
		return v.offLine
	case now.Restart && now.StartHeld:
		return restarts + "; starts with its storage"
	case now.Restart:
		return restarts
	case now.StartHeld:
		return "Starts with its storage"
	}
	return "Off"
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

func (h *updatePages) stackReliabilityOf(ctx context.Context, st *store.Stack) stackReliability {
	v := stackReliability{Stack: st.Name, Ref: h.at(st), may: mayOfContext(ctx)}
	if h.Webhooks == nil {
		v.Off, v.offLine, v.Level = "Brine starts and restarts nothing by itself. "+h.noWebhooks(), "Off", levelOff
		return v
	}
	var err, ownErr error
	v.All, err = h.Webhooks.Reliability(ctx)
	v.Own, ownErr = h.Webhooks.StackReliability(ctx, webhooks.StackID(st.ID, st.CreatedAt))
	if err != nil || ownErr != nil {
		v.Off, v.offLine, v.Level = "The setting cannot be read, so Brine starts and restarts nothing by itself.", "Unknown", levelUnknown
		return v
	}
	if h.readOnlyHost(ctx, st) {
		v.Off, v.offLine, v.Level = "The agent on this stack's host has no deploy access, so nothing is started or restarted.", "Not done", levelWrong
	}
	v.Waits, v.Since = h.Deploys.Waits(st)
	return v
}

// storageMarker finds a mount's or a volume's `expect` in a recipe.
var storageMarker = regexp.MustCompile(`\bexpect\s*[{=]`)

// expectsStorage reports whether a stack's files name a storage marker.
func (h *updatePages) expectsStorage(st *store.Stack) bool {
	files, err := h.Stacks.Files(st.ID)
	return err == nil && slices.ContainsFunc(files, func(name string) bool {
		text, err := h.Stacks.ReadFile(st.ID, name)
		return err == nil && storageMarker.MatchString(text)
	})
}

// holdable reports whether recreating the stack would have it wait for storage:
// its files expect some, and none of its containers is held yet.
func (h *updatePages) holdable(ctx context.Context, st *store.Stack, containers []engine.ContainerInfo) bool {
	return !h.readOnlyHost(ctx, st) && len(containers) > 0 && !slices.ContainsFunc(containers, func(c engine.ContainerInfo) bool { return c.HoldsStorage }) && h.expectsStorage(st)
}

// readOnlyHost is whether the stack's host said that it does not allow deploys.
func (h *updatePages) readOnlyHost(ctx context.Context, st *store.Stack) bool {
	host, _ := h.Deploys.Host(st)
	known, ok := h.hostDirectory(ctx).Get(host)
	return ok && known.Description != nil && known.Description.GetAccess() != agentapi.Access_ACCESS_DEPLOY
}

func (h *updatePages) saveStackReliability(w http.ResponseWriter, r *http.Request) {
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
	made, ok := h.changing(w, r, st.ID)
	if !ok {
		return
	}
	defer made()
	own, valid := stackReliabilityForm(r.PostForm)
	problem := h.noWebhooks() + " Nothing was changed."
	switch {
	case !valid:
		problem = reliabilityProblem(webhooks.ErrInvalid)
	case h.Webhooks != nil:
		problem = ""
		if err := h.Webhooks.SetStackReliability(r.Context(), webhooks.StackID(st.ID, st.CreatedAt), own); err != nil {
			problem = reliabilityProblem(err)
		}
	}
	if problem != "" {
		audit.Failed(w)
	}
	v := h.stackReliabilityOf(r.Context(), st)
	v.Error, v.Saved, v.OOB = problem, problem == "", true
	h.render(w, "stack-reliability", v)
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
