package web

import (
	"net/http"
	"net/url"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/store"
)

// Bringing an app into Brine: New stack, with the recipe written from the
// containers that run on a host. Environment values are read for each request
// and sent to no page; creating reads them again and saves them as variables.

type bringPageData struct {
	pageData
	Project, Host, HostName, Name string
}

// bringResult is what reading a project shows: why it cannot be brought in, or
// the recipe and what to know of it.
type bringResult struct {
	Error, Stack     string
	Recipe           string
	Blockers         []string
	Volumes, Folders []string
	Variables        []host.ComposeVariable
	Secrets          []host.ComposeSecret
	Notes            []string
}

// bringAgents reaches the agents of hosts, or nil when this Brine has none.
func (h *Handler) bringAgents() dill.HostAgents {
	switch {
	case h.hostDeploy != nil:
		return h.hostDeploy.Dir
	case h.hosts != nil:
		return h.hosts.dir
	}
	return nil
}

// bringHost is whether id names this machine or a paired host.
func (h *Handler) bringHost(id string) bool {
	if id == hostdeploy.LocalHost {
		return true
	}
	if h.hosts == nil {
		return false
	}
	_, paired := h.hosts.dir.Get(id)
	return paired
}

func (h *Handler) bringPage(w http.ResponseWriter, r *http.Request) {
	project, on := r.URL.Query().Get("project"), r.URL.Query().Get("host")
	if !host.ValidComposeProject(project) || len(project) > 128 || !h.bringHost(on) {
		http.Error(w, "No such Compose project or host", http.StatusNotFound)
		return
	}
	data := &bringPageData{pageData: pageData{Page: "stacks", ParentHref: "/containers"}, Project: project, Host: on, HostName: h.hostName(on)}
	if store.ValidateStackName(project) == nil {
		data.Name = project
	}
	h.render(w, r, "stacks/bring.html", data)
}

// bringRead reads the project the form names. It stores nothing.
func (h *Handler) bringRead(w http.ResponseWriter, r *http.Request) (dill.Running, string) {
	name, on := r.PostFormValue("name"), r.PostFormValue("host")
	if err := store.ValidateStackName(name); err != nil {
		return dill.Running{}, err.Error()
	}
	if !h.bringHost(on) {
		return dill.Running{}, "That host is not paired."
	}
	audit.NoteObject(r.Context(), name)
	running, err := dill.FromHost(r.Context(), h.bringAgents(), on, r.PostFormValue("project"), name)
	if err != nil {
		return running, err.Error()
	}
	return running, ""
}

func (h *Handler) bringPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		h.renderPartial(w, r, "bring-result", bringResult{Error: "Invalid form data"})
		return
	}
	running, why := h.bringRead(w, r)
	if why != "" {
		h.renderPartial(w, r, "bring-result", bringResult{Error: why})
		return
	}
	h.renderPartial(w, r, "bring-result", bringResult{Stack: r.PostFormValue("name"), Recipe: string(running.Result.Pkl),
		Blockers: running.Blockers, Volumes: running.Volumes, Folders: running.Folders,
		Variables: running.Result.Variables, Secrets: running.Result.Secrets, Notes: running.Result.Notes})
}

// bringCreate reads the project again for its values, then saves the recipe as
// edited with all of its variables, or nothing.
func (h *Handler) bringCreate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	refuse := func(message string) { h.renderAlert(w, "error", "Stack not created. "+message) }
	r.Body = http.MaxBytesReader(w, r.Body, maxComposeForm)
	if err := r.ParseForm(); err != nil {
		refuse("Invalid or oversized form data.")
		return
	}
	name, on, project, recipe := r.PostFormValue("name"), r.PostFormValue("host"), r.PostFormValue("project"), r.PostFormValue("filecontent")
	if recipe == "" {
		refuse("The recipe is empty.")
		return
	}
	running, why := h.bringRead(w, r)
	if why != "" {
		refuse(why)
		return
	}
	if h.variableModeDisabled() || h.agent.Dill().Variables == nil {
		refuse("Variables are unavailable.")
		return
	}
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	if _, err := h.agent.Dill().Variables.CreateStack(r.Context(), name, "compose.pkl",
		map[string]string{"compose.pkl": pkl.WithStackName(recipe, name)}, running.Result.Values, h.variableAuthority(r)); err != nil {
		refuse(err.Error())
		return
	}
	if on != hostdeploy.LocalHost {
		if err := h.store.SetHost(name, on); err != nil {
			refuse("The stack was created, but its target could not be set. Set it under Details before you plan.")
			return
		}
	}
	if err := h.store.RecordChange(name, auth.By(r.Context())); err != nil {
		refuse("The stack was created, but who made it could not be saved.")
		return
	}
	w.Header().Set("HX-Redirect", "/stacks/"+name+"/edit?brought="+project)
	w.WriteHeader(http.StatusOK)
}

// broughtProject is the project a stack just made was read from, for the
// editor's next steps.
func broughtProject(r *http.Request) string {
	if project := r.URL.Query().Get("brought"); len(project) <= 128 && host.ValidComposeProject(project) {
		return project
	}
	return ""
}

// offerBring puts Bring into Brine on the groups of other tools that are a
// Compose project, for an owner.
func (t *ctrTree) offerBring(m may) {
	if !m.CanOwn() {
		for i := range t.Others {
			t.Others[i].Bring = ""
		}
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
	return "/stacks/new?" + url.Values{"host": {on}, "project": {name}}.Encode()
}
