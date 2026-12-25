package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostengine"
	"github.com/umayr/brine/internal/hosts"
)

// groupsOn is whether the Containers page groups its containers by host: only
// when the owner is signed in and at least one host is paired. Otherwise the
// page is the one it has always been.
func (h *Handler) groupsOn(r *http.Request) bool {
	return h.fleet != nil && auth.IsAccount(r) && len(h.fleet.dir.List()) > 0
}

// containerGroupsPage builds the groups of the list: this host first, then the
// paired hosts by name. A group that has not been read yet is a skeleton, which
// reads itself when it is on screen.
func (h *containerPages) containerGroupsPage(w http.ResponseWriter, r *http.Request, data *containerListData) bool {
	groups, _, ok := h.groupsPage(w, r, kindContainers)
	data.Groups = groups
	return ok
}

// groupsPage is the skeletons of a page that lists one kind of inventory by host,
// and the hosts that narrow it with ?host=.
func (h *containerPages) groupsPage(w http.ResponseWriter, r *http.Request, kind string) (groups []hostGroup, choices []scopeChoice, ok bool) {
	scope, ok := h.scoped(w, r)
	if !ok {
		return nil, nil, false
	}
	names := h.hostNames(r.Context())
	if scope.Covers(localGroupID) {
		groups = append(groups, localSkeleton(kind, names[localGroupID]))
	}
	for _, host := range h.fleet.dir.List() {
		if scope.Covers(host.ID) {
			g := h.fleet.engines.skeleton(host, kind)
			g.Name = names[host.ID]
			groups = append(groups, g)
		}
	}
	return groups, scope.Choices, true
}

// containerGroup is one host's group, read now. ?kind= says what to list; it is
// the containers when absent.
func (h *containerPages) containerGroup(w http.ResponseWriter, r *http.Request) {
	if !h.hostsReadAllowed(w, r) {
		return
	}
	kind := r.URL.Query().Get("kind")
	switch kind {
	case "":
		kind = kindContainers
	case kindContainers, kindImages, kindResources:
	default:
		http.Error(w, "Unknown inventory", http.StatusBadRequest)
		return
	}
	id := chi.URLParam(r, "host")
	var g hostGroup
	if id == localGroupID {
		g = h.localGroupOf(r.Context(), kind)
		if kind == kindResources && g.State == groupRows {
			g.Net = h.objects.localNetworks(r, &g.Resources)
			g.Count = resourceCount(g.Resources)
		}
	} else {
		host, ok := h.fleet.dir.Get(id)
		if !ok {
			http.Error(w, "Host not found", http.StatusNotFound)
			return
		}
		g = h.fleet.engines.groupOf(r.Context(), host, kind)
		g.Name = h.hostName(host.ID)
		if kind == kindResources && (g.State == groupRows || g.State == groupStale) {
			g.Net = h.objects.networkList(r, host, g.Name, g.Resources)
			// What was read earlier is not acted on.
			if g.State == groupStale {
				g.Net.Off = "These may be out of date."
			}
		}
	}
	g.limit(mayOf(r))
	if kind == kindContainers {
		g.Tree = containerTree(g.ID, g.Name, h.namedImages(g.Containers), h.brineStacks(), g.State == groupStale)
		g.Tree.offerBring(mayOf(r))
	}
	h.render(w, "container-group", g)
}

// ---------------------------------------------------------------- detail

type remoteContainer struct {
	HostID, HostName string
	// Base is where the actions are sent, and Href the container's page.
	Base, Href string
	// Actions are all three, whatever the state: the page does not reload after
	// a change, as this host's detail page does not.
	Actions    []rowAction
	LogsURL    string
	MetricsURL string
	Why        string
}

// remoteHost finds the paired host an owner's request names.
func (h *containerPages) remoteHost(w http.ResponseWriter, r *http.Request, param string) (hosts.Host, bool) {
	host, ok := h.fleet.dir.Get(chi.URLParam(r, param))
	if !ok {
		http.Error(w, "Host not found", http.StatusNotFound)
	}
	return host, ok
}

func (h *containerPages) hostContainerDetail(w http.ResponseWriter, r *http.Request) {
	if !h.hostsReadAllowed(w, r) {
		return
	}
	host, ok := h.remoteHost(w, r, "id")
	if !ok {
		return
	}
	if !host.Connected {
		http.Error(w, hostDownText(host)+" The container can't be read.", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), h.fleet.engines.timeout)
	defer cancel()
	c, err := h.fleet.engines.Engine(host.ID).InspectContainer(ctx, chi.URLParam(r, "cid"))
	err = readFailed(ctx, err)
	switch {
	case err == nil:
	case errors.Is(err, cerrdefs.ErrNotFound):
		http.Error(w, "Container not found", http.StatusNotFound)
		return
	case hostengine.TimedOut(err):
		http.Error(w, host.Name+" didn't answer in "+timeoutText(h.fleet.engines.timeout)+".", http.StatusGatewayTimeout)
		return
	default:
		http.Error(w, host.Name+" could not read this container.", http.StatusBadGateway)
		return
	}
	why := changeRefusal(host)
	service := h.hostServiceOK(host, c)
	attachRestarts(ctx, h.fleet.engines.Engine(host.ID), c)
	data := &containerDetailData{
		pageData:         h.head(r, "containers").under("/containers?host=" + host.ID),
		Crumbs:           []Crumb{{Label: "Containers", Href: "/containers"}, {Label: host.Name, Href: "/containers?host=" + host.ID}, {Label: c.Name}},
		Container:        shownLabels(r, &h.namedImages([]engine.ContainerInfo{*c})[0]),
		MetricsAvailable: remoteMetrics(host, h.fleet.engines.Engine(host.ID)),
		ConsoleAvailable: h.console.consoleShown(r, host.ID) && engine.ConsoleCandidate(c),
		Remote: &remoteContainer{
			HostID: host.ID, HostName: host.Name, Why: why,
			Base: "/web/hosts/" + host.ID + "/containers/" + c.ID, Href: "/hosts/" + host.ID + "/containers/" + c.ID, Actions: allowedActions(detailActions(*c, why, service), mayOf(r)),
			LogsURL:    "/web/hosts/" + host.ID + "/containers/" + c.ID + "/logs",
			MetricsURL: "/web/hosts/" + host.ID + "/containers/" + c.ID + "/metrics",
		},
	}
	h.render(w, "containers/detail.html", data)
}

// remoteMetrics is whether a host reports a container's readings. An older agent
// says that it does on Podman too, but has no CPU there.
func remoteMetrics(host hosts.Host, e engine.Engine) bool {
	d := host.Description
	feature := agentapi.Feature_FEATURE_CONTAINER_STATS
	if d.GetEngine().GetKind() != agentapi.EngineKind_ENGINE_KIND_DOCKER {
		feature = agentapi.Feature_FEATURE_PODMAN_STATS
	}
	return host.Connected && d != nil && hasFeature(d, feature) && engine.Offers[engine.ContainerMetricsReader](e)
}

func (h *containerPages) hostContainerMetrics(w http.ResponseWriter, r *http.Request) {
	if !h.hostsReadAllowed(w, r) {
		return
	}
	host, ok := h.remoteHost(w, r, "host")
	if !ok {
		return
	}
	e := h.fleet.engines.Engine(host.ID)
	if !remoteMetrics(host, e) {
		http.NotFound(w, r)
		return
	}
	data := containerMetricsData{Unavailable: true}
	ctx, cancel := context.WithTimeout(r.Context(), h.fleet.engines.timeout)
	defer cancel()
	if m, err := e.(engine.ContainerMetricsReader).ReadContainerMetrics(ctx, chi.URLParam(r, "id")); err == nil {
		data = projectContainerMetrics(m, time.Now())
	}
	h.render(w, "container-metrics", data)
}

func (h *logPages) hostContainerLogs(w http.ResponseWriter, r *http.Request) {
	if !h.hostsReadAllowed(w, r) {
		return
	}
	host, ok := h.containers.remoteHost(w, r, "host")
	if !ok {
		return
	}
	if !host.Connected {
		http.Error(w, "Container logs unavailable", http.StatusBadGateway)
		return
	}
	h.streamContainerLogs(w, r, host.ID, func() engine.Engine { return h.fleet.engines.Engine(host.ID) }, chi.URLParam(r, "id"))
}

// ---------------------------------------------------------------- changes

// hostContainerChange asks a paired host's agent to start, stop or restart a
// container. Only an owner's browser session may. The page's own idea of the
// host's access is only a shortcut; the agent's answer decides.
func (h *containerPages) hostContainerChange(verb string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if h.fleet == nil {
			http.NotFound(w, r)
			return
		}
		if !auth.CookieAuthenticated(r) {
			http.Error(w, "Changing a container needs someone signed in with a browser session.", http.StatusForbidden)
			return
		}
		host, ok := h.fleet.dir.Get(chi.URLParam(r, "host"))
		if !ok {
			http.Error(w, "Host not found", http.StatusNotFound)
			return
		}
		ref := chi.URLParam(r, "id")
		if why := changeRefusal(host); why != "" {
			refuse(w, http.StatusForbidden, "Not allowed", why)
			return
		}
		if !host.Connected {
			refuse(w, http.StatusServiceUnavailable, "Not sent", hostDownText(host)+" Nothing was sent.")
			return
		}
		e := h.fleet.engines.Engine(host.ID)
		readCtx, cancel := context.WithTimeout(r.Context(), h.fleet.engines.timeout)
		c, err := e.InspectContainer(readCtx, ref)
		cancel()
		switch {
		case errors.Is(err, cerrdefs.ErrNotFound):
			refuse(w, http.StatusNotFound, "Not found", "That container was not found on "+host.Name+". Nothing was sent.")
			return
		case err != nil:
			refuse(w, http.StatusBadGateway, "Not sent", host.Name+" could not read the container, so nothing was sent.")
			return
		}
		managed := engine.DillAssociated(c)
		emergency := verb == "stop" && r.PostFormValue("emergency") == "1"
		if emergency {
			audit.NoteOption(r.Context(), "emergency")
		}
		switch {
		case emergency && !auth.OwnerAct(r.Context()):
			refuse(w, http.StatusForbidden, "Not sent", "Only an owner may make an emergency stop.")
			return
		case managed && emergency:
			slog.Warn("emergency stop of Dill-managed container bypasses Dill", "host", host.ID, "container", c.ID, "stack", c.Labels["dill.stack"], "service", c.Labels["dill.service"], "actor", auth.Identity(r))
		case managed:
			// Through the agent, for the one service, when Brine deploys this
			// container's stack to this host; otherwise it stays Dill's.
			if stack, service, ok := h.hostService(host, c); ok {
				h.hostServiceChange(w, r, host, c, stack, service, verb)
				return
			}
			refuse(w, http.StatusConflict, "Managed by Dill", textManaged)
			return
		}

		// The request's deadline is the lifecycle one. It is not the read deadline.
		var call func(context.Context, string) error
		switch verb {
		case "start":
			call = e.StartContainer
		case "stop":
			call = e.StopContainer
		default:
			call = e.RestartContainer
		}
		err = call(r.Context(), c.ID)
		switch {
		case err == nil:
			h.hostChanged(w, r, host, c.ID, hostNotice{}, false)
		case errors.Is(err, hostengine.ErrResultUnknown):
			h.hostChanged(w, r, host, c.ID, hostNotice{Title: "Result unknown", Tone: "warn"}, true)
		default:
			status, title, text, unknown := changeFailure(host, c, verb, emergency, err)
			if unknown {
				h.hostChanged(w, r, host, c.ID, hostNotice{Title: "Result unknown", Tone: "warn"}, true)
				return
			}
			refuse(w, status, title, text)
		}
	}
}

// changeFailure says what a failed change means. A reason the agent gave says
// nothing was changed; anything Brine cannot place is unknown, never success.
func changeFailure(host hosts.Host, c *engine.ContainerInfo, verb string, emergency bool, err error) (status int, title, text string, unknown bool) {
	switch {
	case errors.Is(err, cerrdefs.ErrPermissionDenied):
		return http.StatusForbidden, "Not allowed", textReadOnly(host.Name), false
	case errors.Is(err, cerrdefs.ErrNotImplemented):
		// The agent refuses Dill's containers and its own. Brine knows the
		// first by their labels, so this is the agent itself.
		if engine.DillAssociated(c) || verb == "start" {
			return http.StatusConflict, "Managed by Dill", textManaged, false
		}
		return http.StatusConflict, "Not allowed", textSelf, false
	case errors.Is(err, cerrdefs.ErrNotFound):
		return http.StatusNotFound, "Not found", "That container was not found on " + host.Name + ". Nothing was changed.", false
	case errors.Is(err, cerrdefs.ErrConflict):
		return http.StatusConflict, "Busy", host.Name + " is already changing this container. Nothing was changed.", false
	case errors.Is(err, cerrdefs.ErrUnavailable):
		if agentapi.ReasonOf(err) == agentapi.ReasonEngineUnavailable {
			return http.StatusBadGateway, "Not changed", host.Name + "'s container engine is not answering. Nothing was changed.", false
		}
		return http.StatusBadGateway, "Not sent", host.Name + " could not be reached. Nothing was sent.", false
	case errors.Is(err, cerrdefs.ErrInvalidArgument), errors.Is(err, cerrdefs.ErrResourceExhausted):
		return http.StatusBadGateway, "Not changed", host.Name + " refused the request. Nothing was changed.", false
	}
	return 0, "", "", true
}

// hostChanged answers after a change was sent: it reads the container again and
// shows what it found. An unknown result says so, whatever the read finds.
func (h *containerPages) hostChanged(w http.ResponseWriter, r *http.Request, host hosts.Host, id string, notice hostNotice, unknown bool) {
	// The change may have outlived the request, but the answer to it is still
	// worth reading.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), h.fleet.engines.timeout)
	defer cancel()
	e := h.fleet.engines.Engine(host.ID)
	c, err := e.InspectContainer(ctx, id)
	if err != nil {
		text := "The change was accepted, but " + host.Name + " could not be read again, so the container's state is unknown."
		if unknown {
			text = "The result is unknown; the container could not be read."
		}
		setNotice(w, hostNotice{Title: "Not confirmed", Text: text, Tone: "warn"})
		http.Error(w, text, http.StatusBadGateway)
		return
	}
	if unknown {
		notice.Text = "The result is unknown; the container was read again."
	}
	setNotice(w, notice)
	h.renderChanged(w, r, c)
}

// detailActions are start, stop and restart. A container Dill manages has its
// stop turned into the emergency one; its start and restart are off unless they
// go through the agent for its service.
func detailActions(c engine.ContainerInfo, why string, service bool) []rowAction {
	managed := engine.DillAssociated(&c)
	actions := []rowAction{{Label: "Start", Verb: "start"}, {Label: "Stop", Verb: "stop"}, {Label: "Restart", Verb: "restart"}}
	if managed {
		actions[1] = rowAction{Label: "Emergency stop", Verb: "stop", Emergency: true}
		if !service {
			actions[0].Off, actions[0].Why = true, textManaged
			actions[2].Off, actions[2].Why = true, textManaged
		}
	}
	// The agent refuses both for itself.
	if c.Self {
		for _, i := range []int{1, 2} {
			actions[i].Off, actions[i].Why = true, textSelf
		}
	}
	if why != "" {
		for i := range actions {
			actions[i].Off, actions[i].Why = true, why
		}
	}
	return actions
}
