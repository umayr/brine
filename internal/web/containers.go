package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
)

// containerPages are the containers of every host, and starting and stopping them.
type containerPages struct{ *Handler }

func (h *containerPages) routes(r router) {
	r.short.Get("/containers", h.containerList)
	r.short.Get("/web/containers", h.containerRows)
	r.short.Get("/web/host-groups/{host}", h.containerGroup)
	r.short.Get("/containers/{id}", h.containerDetail)
	r.short.Get("/web/containers/{id}/metrics", h.containerMetrics)
	r.long.Post("/web/containers/{id}/start", h.containerStart)
	r.long.Post("/web/containers/{id}/stop", h.containerStop)
	r.long.Post("/web/containers/{id}/restart", h.containerRestart)
	r.short.Get(hostsPath+"/{id}/containers/{cid}", h.hostContainerDetail)
	r.short.Get("/web/hosts/{host}/containers/{id}/metrics", h.hostContainerMetrics)
	r.long.Post("/web/hosts/{host}/containers/{id}/start", h.hostContainerChange("start"))
	r.long.Post("/web/hosts/{host}/containers/{id}/stop", h.hostContainerChange("stop"))
	r.long.Post("/web/hosts/{host}/containers/{id}/restart", h.hostContainerChange("restart"))
}

func (h *containerPages) containerList(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.scoped(w, r); !ok {
		return
	}
	data := &containerListData{pageData: h.head(r, "containers")}
	if h.fleetOn(r) && !h.containerGroupsPage(w, r, data) {
		return
	}
	h.render(w, "containers/index.html", data)
}

// shownLabels is c as r's role may read it: below deployer, label names only.
func shownLabels(r *http.Request, c *engine.ContainerInfo) *engine.ContainerInfo {
	if auth.SeesValues(r) {
		return c
	}
	named := c.LabelNames()
	return &named
}

func (h *containerPages) containerDetail(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	c, err := h.Agent.Engine().InspectContainer(r.Context(), id)
	if err != nil {
		http.Error(w, "Container not found", http.StatusNotFound)
		return
	}
	attachRestarts(r.Context(), h.Agent.Engine(), c)
	h.render(w, "containers/detail.html", &containerDetailData{
		Ask:              askToRestart(r.Context(), h.Agent.Engine(), *c),
		pageData:         h.head(r, "containers").under("/containers"),
		Crumbs:           []Crumb{{Label: "Containers", Href: "/containers"}, {Label: c.Name}},
		Container:        shownLabels(r, &h.marked(localGroupID, h.brineStacks(), []engine.ContainerInfo{*c})[0]),
		MetricsAvailable: h.hasContainerMetrics(),
		ConsoleAvailable: h.console.consoleShown(r, "") && engine.ConsoleCandidate(c),
		OwnWhy:           engine.ErrOwnContainer.Error() + ".",
	})
}

// --- HTMX partials ---

func (h *containerPages) containerRows(w http.ResponseWriter, r *http.Request) {
	read, err := h.engines.ReadContainers(r.Context(), hostdeploy.LocalHost)
	if err != nil {
		h.render(w, "container-list-error", err.Error())
		return
	}
	containers := read.Containers
	engine.AttachRestartCounts(r.Context(), h.Agent.Engine(), containers)
	stacks := h.brineStacks()
	tree := containerTree(localGroupID, h.machineName(r.Context()), h.addressName(localGroupID), h.marked(localGroupID, stacks, containers), stacks, false)
	tree.offerBring(mayOf(r))
	h.renderPacked(w, r, "container-tree", tree)
}

// managedContainerAction routes a Dill-associated container's lifecycle action
// through Dill for its one service. It reports whether the request was handled;
// unmanaged containers and explicit emergency stops use the engine directly.
func (h *containerPages) managedContainerAction(w http.ResponseWriter, r *http.Request, id, action string) bool {
	// Before anything else: neither Dill nor the engine may take Brine away.
	if action != "start" {
		switch err := engine.RefuseOwn(r.Context(), h.Agent.Engine(), id); {
		case errors.Is(err, engine.ErrOwnContainer):
			http.Error(w, err.Error()+".", http.StatusConflict)
			return true
		case err != nil:
			http.Error(w, "Container action could not be confirmed", http.StatusBadGateway)
			return true
		}
	}
	if action == "stop" && r.PostFormValue("emergency") == "1" {
		audit.NoteOption(r.Context(), "emergency")
		if !auth.OwnerAct(r.Context()) {
			http.Error(w, "Only an owner may make an emergency stop", http.StatusForbidden)
			return true
		}
		if c, err := h.Agent.Engine().InspectContainer(r.Context(), id); err == nil && c != nil && engine.DillAssociated(c) {
			slog.Warn("emergency stop of Dill-managed container bypasses Dill", "container", c.ID, "stack", c.Labels["dill.stack"], "service", c.Labels["dill.service"], "actor", auth.Identity(r))
		}
		return false
	}
	t, err := agent.ResolveManagedService(r.Context(), h.Agent, h.Stacks, id)
	if err == nil && t == nil {
		return false
	}
	var refusal *agent.ManagedRefusal
	switch {
	case err == nil && h.Deploys.LocalOn():
		h.agentServiceAction(w, r, id, t, action)
	case err == nil:
		http.Error(w, h.Deploys.LocalOff()+". No action was taken.", http.StatusServiceUnavailable)
	case errors.Is(err, agent.ErrInspectUnavailable):
		http.Error(w, "Container action could not be confirmed", http.StatusBadGateway)
	case errors.As(err, &refusal):
		http.Error(w, refusal.Message, http.StatusConflict)
	default:
		http.Error(w, "Dill "+action+" failed; check the stack and retry", http.StatusBadGateway)
	}
	return true
}

// agentServiceAction runs a managed container's start, stop or restart through
// Brine's own agent, for its one service, as the stack's own actions run: plan,
// then apply that plan, saved before it is sent and never resent. What a person
// would have to review first is refused, as for the API, and nothing is sent.
func (h *containerPages) agentServiceAction(w http.ResponseWriter, r *http.Request, id string, t *agent.ManagedService, action string) {
	stack, err := h.Stacks.Find("", t.Stack)
	if err != nil {
		http.Error(w, "Owning stack is not registered in Brine; no action was taken", http.StatusConflict)
		return
	}
	if host, _ := h.Deploys.Host(stack); host != hostdeploy.LocalHost {
		http.Error(w, "Owning stack deploys to a host, not Brine's own; no action was taken", http.StatusConflict)
		return
	}
	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
	defer cancel()
	rec, refusal, jobs, asked := h.serviceRun(ctx, r, hostdeploy.LocalHost, t.Stack, t.Service, hostdeploy.Action(action))
	if asked != nil {
		refuseNotNow(w, asked)
		return
	}
	if jobs != "" {
		refuseForJobs(w, refusal, jobs)
		return
	}
	if refusal != "" {
		http.Error(w, refusal, http.StatusConflict)
		return
	}
	switch {
	case rec != nil && rec.Final() && rec.Outcome == hostdeploy.OutcomeSucceeded:
		h.renderContainerRow(w, r, id)
	case rec != nil && rec.Final():
		http.Error(w, "Dill "+action+" of "+t.Service+" ended "+string(rec.Outcome)+"; open the stack's History for the reason", http.StatusBadGateway)
	default:
		http.Error(w, "Dill "+action+" outcome could not be confirmed; the displayed state may be stale. Open the stack's History before retrying", http.StatusBadGateway)
	}
}

func (h *containerPages) containerStart(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if h.managedContainerAction(w, r, id, "start") {
		return
	}
	if err := h.Agent.Engine().StartContainer(r.Context(), id); err != nil {
		http.Error(w, "Container action could not be confirmed", http.StatusBadGateway)
		return
	}
	h.renderContainerRow(w, r, id)
}

func (h *containerPages) containerStop(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if h.managedContainerAction(w, r, id, "stop") {
		return
	}
	if err := h.Agent.Engine().StopContainer(r.Context(), id); err != nil {
		http.Error(w, "Container action could not be confirmed", http.StatusBadGateway)
		return
	}
	h.renderContainerRow(w, r, id)
}

func (h *containerPages) containerRestart(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if h.managedContainerAction(w, r, id, "restart") {
		return
	}
	if err := h.Agent.Engine().RestartContainer(r.Context(), id); err != nil {
		http.Error(w, "Container action could not be confirmed", http.StatusBadGateway)
		return
	}
	h.renderContainerRow(w, r, id)
}

func (h *containerPages) renderContainerRow(w http.ResponseWriter, r *http.Request, id string) {
	c, err := h.Agent.Engine().InspectContainer(r.Context(), id)
	if err != nil {
		http.Error(w, "Container action could not be confirmed", http.StatusBadGateway)
		return
	}
	h.renderChanged(w, r, localGroupID, c)
}

// renderChanged answers a change to a container: its state for the container's
// own page, which asks for it, and nothing for a list, which reads itself again.
func (h *containerPages) renderChanged(w http.ResponseWriter, r *http.Request, host string, c *engine.ContainerInfo) {
	if r.URL.Query().Get("view") == "state" {
		h.render(w, "container-state", &h.marked(host, h.brineStacks(), []engine.ContainerInfo{*c})[0])
	}
}

// attachRestarts fills in one container's restart count, where it is reported.
func attachRestarts(ctx context.Context, eng engine.Engine, c *engine.ContainerInfo) {
	row := []engine.ContainerInfo{*c}
	engine.AttachRestartCounts(ctx, eng, row)
	*c = row[0]
}

// askToRestart is restartQuestion for a container's own page. A list that
// cannot be read asks nothing: the restart does the same.
func askToRestart(ctx context.Context, eng engine.Engine, c engine.ContainerInfo) string {
	if !engine.DillAssociated(&c) {
		return ""
	}
	list, err := eng.ListContainers(ctx)
	if err != nil {
		return ""
	}
	return restartQuestion(list, c)
}

type containerListData struct {
	pageData
	// Groups is empty unless hosts are paired; the page is then the plain list.
	Groups []hostGroup
}

type containerDetailData struct {
	pageData
	Crumbs           []Crumb
	Container        *engine.ContainerInfo
	ConsoleAvailable bool
	MetricsAvailable bool
	// Ask is asked before a restart of one whose network others share.
	Ask string
	// OwnWhy is why Brine's own container is neither stopped nor restarted.
	OwnWhy string
	// Remote is set for a container of a paired host.
	Remote *remoteContainer
}
