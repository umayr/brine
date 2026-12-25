package web

import (
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/store"
)

// bringPages make stacks from a Compose file or from what already runs.
type bringPages struct {
	*Handler
	startFile string // the settings of stacks brought in
}

func (h *bringPages) routes(r router) {
	// Not under /stacks, so that no stack name is shadowed.
	r.short.Post("/web/compose", h.stackCompose)
	r.short.Post("/web/compose/stacks", h.composeCreate)
	r.short.Post("/web/compose/running", h.bringPreview)
	r.short.Post("/web/compose/running/stacks", h.bringCreate)
	r.short.Post("/web/compose/several", h.bringSeveralPreview)
	r.short.Post("/web/compose/several/stacks", h.bringSeveralMake)
	r.short.Post("/settings/general/brought-in", h.settingsBringStart)
}

// Bringing an app into Brine: New stack, with the recipe written from the
// containers that run on a host. Environment values are read for each request
// and sent to no page; creating reads them again and saves them as variables.
// Several apps have a page of their own, in bring_several.go.

type bringPageData struct {
	pageData
	Host, HostName string
	// Project and Name are for one app, Projects for several.
	Project, Name string
	Projects      []string
}

// bringApp is what a review shows of one app: why it cannot be brought in, or
// the recipe and what to know of it.
type bringApp struct {
	Error, Project, Stack string
	Recipe                string
	Blockers              []string
	Volumes, Folders      []string
	Variables             []host.ComposeVariable
	Secrets               []host.ComposeSecret
	Notes                 []string
	// Services are all of the app's, and none from an agent that cannot bring in
	// a part.
	Services []bringService
	Shared   []*agentapi.SharedPart
	// Together says that the chosen services cannot be split from the rest.
	Together bool
	Version  string
}

type bringService struct {
	Name            string
	Running, Chosen bool
}

func newBringApp(app dill.App, running dill.Running) bringApp {
	out := bringApp{Project: app.Project, Stack: app.Name, Recipe: string(running.Result.Pkl), Blockers: running.Blockers,
		Volumes: running.Volumes, Folders: running.Folders, Variables: running.Result.Variables, Secrets: running.Result.Secrets,
		Notes: running.Result.Notes, Shared: running.Shared, Together: !running.Apart(), Version: running.Version}
	for _, s := range running.Services {
		out.Services = append(out.Services, bringService{s.GetName(), s.GetRunning(), len(app.Services) == 0 || slices.Contains(app.Services, s.GetName())})
	}
	return out
}

// Made are the shared networks and volumes that Compose made for the project.
func (a bringApp) Made() string {
	var names []string
	for _, p := range a.Shared {
		if p.GetByCompose() {
			names = append(names, p.GetName())
		}
	}
	return strings.Join(names, ", ")
}

// bringResult is the review of one app.
type bringResult struct {
	bringApp
	// Start is nil without a browser session, which its settings need.
	Start *bringStartView
}

// bringStartFor is what the review offers of the settings.
func (h *bringPages) bringStartFor(r *http.Request) *bringStartView {
	if !auth.IsOwner(r) || !auth.CookieAuthenticated(r) {
		return nil
	}
	v := h.bringStartView()
	return &v
}

// bringStartOf reads the settings from a review's form, or gives nil when it
// had none.
func (h *bringPages) bringStartOf(r *http.Request) (*bringStart, string) {
	if h.bringStartFor(r) == nil || r.PostForm.Get("start") == "" {
		return nil, ""
	}
	s := bringStartForm(r)
	if !s.valid() {
		return nil, badRule
	}
	return &s, ""
}

// bringHost is whether id names this machine or a paired host.
func (h *bringPages) bringHost(id string) bool {
	if id == hostdeploy.LocalHost {
		return true
	}
	if h.fleet == nil {
		return false
	}
	_, paired := h.fleet.dir.Get(id)
	return paired
}

// bringTarget is the host as a stack's target.
func bringTarget(on string) string {
	if on == hostdeploy.LocalHost {
		return ""
	}
	return on
}

func (h *bringPages) bringPage(w http.ResponseWriter, r *http.Request) {
	var projects []string
	on := r.URL.Query().Get("host")
	for _, project := range r.URL.Query()["project"] {
		if !host.ValidComposeProject(project) || len(project) > 128 {
			http.Error(w, "No such Compose project or host", http.StatusNotFound)
			return
		}
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
	}
	if len(projects) == 0 || !h.bringHost(on) {
		http.Error(w, "No such Compose project or host", http.StatusNotFound)
		return
	}
	data := &bringPageData{pageData: h.head(r, "stacks").under("/containers"), Host: on, HostName: h.hostName(on), Projects: projects}
	if len(projects) > 1 {
		h.render(w, "stacks/bring-several.html", data)
		return
	}
	data.Project, data.Name = projects[0], stackNameFor(projects[0])
	h.render(w, "stacks/bring.html", data)
}

// stackNameFor is the project's name when a stack can have it, else "".
func stackNameFor(project string) string {
	if store.ValidateNewStackName(project) == nil {
		return project
	}
	return ""
}

// bringRead reads the app the form names. It stores nothing. What it returns
// beside a refusal is what is known of the app all the same.
func (h *bringPages) bringRead(r *http.Request) (dill.App, dill.Running, string) {
	app := dill.App{Project: r.PostFormValue("project"), Name: r.PostFormValue("name"), Services: r.PostForm["service"]}
	on := r.PostFormValue("host")
	if err := store.ValidateNewStackName(app.Name); err != nil {
		return app, dill.Running{}, err.Error()
	}
	if !h.bringHost(on) {
		return app, dill.Running{}, "That host is not paired."
	}
	audit.NoteObject(r.Context(), app.Name)
	// The form lists the services, and none of them is ticked.
	if r.PostForm.Get("choose") != "" && len(app.Services) == 0 {
		return app, dill.Running{}, "Choose at least one service, then read again."
	}
	running, err := dill.FromHost(r.Context(), h.Deploys.Requests.Dir, on, app)
	if err != nil {
		return app, running, err.Error()
	}
	return app, running, ""
}

func (h *bringPages) bringPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if err := r.ParseForm(); err != nil {
		h.render(w, "bring-result", bringResult{bringApp: bringApp{Error: "Invalid form data"}})
		return
	}
	app, running, why := h.bringRead(r)
	result := bringResult{bringApp: newBringApp(app, running), Start: h.bringStartFor(r)}
	result.Error = why
	h.render(w, "bring-result", result)
}

// bringChanged is what is said when the app is no longer what was reviewed.
const bringChanged = "The app or your choice changed since it was read. Read it again."

// bringCreate reads the app again for its values, then saves the recipe as
// edited with all of its variables, or nothing.
func (h *bringPages) bringCreate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	refuse := func(message string) { h.renderAlert(w, "error", "Stack not created. "+message) }
	r.Body = http.MaxBytesReader(w, r.Body, maxComposeForm)
	if err := r.ParseForm(); err != nil {
		refuse("Invalid or oversized form data.")
		return
	}
	recipe := r.PostFormValue("filecontent")
	if recipe == "" {
		refuse("The stack file is empty.")
		return
	}
	start, why := h.bringStartOf(r)
	if why != "" {
		refuse(why)
		return
	}
	app, running, why := h.bringRead(r)
	switch {
	case why != "":
	case !running.Apart():
		why = running.Shared[0].GetText()
	case r.PostForm.Get("version") != running.Version:
		why = bringChanged
	}
	if why != "" {
		refuse(why)
		return
	}
	made, problem := h.makeBrought(r, bringTarget(r.PostFormValue("host")), app.Name, pkl.WithStackName(recipe, app.Name), running, start)
	switch {
	case !made:
		refuse(problem)
	case problem != "":
		h.renderAlert(w, "error", "The stack was created. "+problem)
	default:
		w.Header().Set("HX-Redirect", broughtLink(app, running))
		w.WriteHeader(http.StatusOK)
	}
}

// broughtLink is the page of a stack just made, with what is left to do.
func broughtLink(app dill.App, running dill.Running) string {
	query := url.Values{"brought": {app.Project}}
	if len(app.Services) < len(running.Services) {
		query["service"] = app.Services
	}
	return "/stacks/" + app.Name + "?" + query.Encode()
}

var composeService = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,128}$`)

// broughtFrom is the project a stack just made was read from, and the services
// when it was a part of it, for its page's next steps.
func broughtFrom(r *http.Request) (project, services string) {
	query := r.URL.Query()
	project = query.Get("brought")
	if len(project) > 128 || !host.ValidComposeProject(project) {
		return "", ""
	}
	names := query["service"]
	if slices.ContainsFunc(names, func(name string) bool { return !composeService.MatchString(name) }) {
		return "", ""
	}
	return project, strings.Join(names, " ")
}

// offerBring puts Bring into Brine on the groups of other tools that are a
// Compose project, for an owner.
func (t *ctrTree) offerBring(m may) {
	several := 0
	for i := range t.Others {
		if !m.CanOwn() {
			t.Others[i].Bring = ""
		}
		if t.Others[i].Bring != "" {
			several++
		}
	}
	t.Several = several > 1
	for i, g := range t.Others {
		t.Others[i].Tick, t.Others[i].HostID = t.Several && g.Bring != "", t.Host
	}
}

// bringLink is the address that brings in a group's project, or "" when it is
// not one: every container has to carry the project's label, none may be
// Dill's or the host's agent, and what a host last reported is not offered.
func bringLink(on, name string, list []engine.ContainerInfo, stale bool) string {
	if stale || len(name) > 128 || !host.ValidComposeProject(name) {
		return ""
	}
	for _, c := range list {
		if c.Stack != "" || c.Self || c.Labels[composeProjectLabel] != name {
			return ""
		}
	}
	return bringPageLink(on, name)
}
