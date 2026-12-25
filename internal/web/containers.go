package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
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
	if h.groupsOn(r) && !h.containerGroupsPage(w, r, data) {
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
		pageData:         h.head(r, "containers").under("/containers"),
		Crumbs:           []Crumb{{Label: "Containers", Href: "/containers"}, {Label: c.Name}},
		Container:        shownLabels(r, &h.namedImages([]engine.ContainerInfo{*c})[0]),
		MetricsAvailable: h.hasContainerMetrics(),
		ConsoleAvailable: h.console.consoleShown(r, "") && engine.ConsoleCandidate(c),
	})
}

// --- HTMX partials ---

func (h *containerPages) containerRows(w http.ResponseWriter, r *http.Request) {
	containers, err := h.Agent.Engine().ListContainers(r.Context())
	if err != nil {
		h.render(w, "container-list-error", err.Error())
		return
	}
	tree := containerTree(localGroupID, h.machineName(r.Context()), h.namedImages(containers), h.brineStacks(), false)
	tree.offerBring(mayOf(r))
	h.render(w, "container-tree", tree)
}

// managedContainerAction routes a Dill-associated container's lifecycle action
// through Dill for its one service. It reports whether the request was handled;
// unmanaged containers and explicit emergency stops use the engine directly.
func (h *containerPages) managedContainerAction(w http.ResponseWriter, r *http.Request, id, action string) bool {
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
	stack, err := h.Stacks.Get(t.Stack)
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
	rec, refusal := h.serviceRun(ctx, r, t.Stack, t.Service, hostdeploy.Action(action))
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
	h.renderChanged(w, r, c)
}

// renderChanged answers a change to a container: its state for the container's
// own page, which asks for it, and nothing for a list, which reads itself again.
func (h *containerPages) renderChanged(w http.ResponseWriter, r *http.Request, c *engine.ContainerInfo) {
	if r.URL.Query().Get("view") == "state" {
		h.render(w, "container-state", c)
	}
}

// attachRestarts fills in one container's restart count, where it is reported.
func attachRestarts(ctx context.Context, eng engine.Engine, c *engine.ContainerInfo) {
	row := []engine.ContainerInfo{*c}
	engine.AttachRestartCounts(ctx, eng, row)
	*c = row[0]
}

// containerLogsSSE streams container logs as Server-Sent Events.
func (h *logPages) containerLogsSSE(w http.ResponseWriter, r *http.Request) {
	h.streamContainerLogs(w, r, "", func() engine.Engine { return h.Agent.Engine() }, chi.URLParam(r, "id"))
}

// logOptions reads tail, 1 to 1000 (a paired host's agent refuses "all of
// it"), and follow.
//
// marks is where the page's lost stream had got to.
func logOptions(r *http.Request) (tail int, follow bool, marks map[string]logMark, query url.Values, problem string) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return 0, false, nil, nil, "invalid log options"
	}
	if marks, err = logMarks(query); err != nil {
		return 0, false, nil, nil, err.Error()
	}
	tail, follow = 100, true
	if values, present := query["tail"]; present {
		n, err := 0, error(nil)
		if len(values) == 1 {
			n, err = strconv.Atoi(values[0])
		}
		if err != nil || n < 1 || n > 1000 {
			return 0, false, nil, nil, "tail must be between 1 and 1000"
		}
		tail = n
	}
	if values, present := query["follow"]; present {
		if len(values) != 1 || (values[0] != "0" && values[0] != "1") {
			return 0, false, nil, nil, "follow must be 0 or 1"
		}
		follow = values[0] == "1"
	}
	return tail, follow, marks, query, ""
}

// logContext ends a read of logs after limit, and when the session that asked
// for it ends.
func (h *logPages) logContext(w http.ResponseWriter, r *http.Request, limit time.Duration) (context.Context, func(), bool) {
	ctx, release := r.Context(), func() {}
	if auth.CookieAuthenticated(r) {
		live, done, ok := h.Auth.SessionContext(r)
		if !ok {
			http.Error(w, "Log session unavailable", http.StatusForbidden)
			return nil, nil, false
		}
		ctx, release = live, done
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	return ctx, func() { cancel(); release() }, true
}

func logLimit(follow bool) time.Duration {
	if follow {
		return 5 * time.Minute
	}
	return 15 * time.Second
}

// streamContainerLogs streams one container's logs from an engine, this host's
// (host "") or a paired host's.
func (h *logPages) streamContainerLogs(w http.ResponseWriter, r *http.Request, host string, eng func() engine.Engine, id string) {
	tail, follow, marks, _, problem := logOptions(r)
	if problem != "" {
		http.Error(w, problem, http.StatusBadRequest)
		return
	}
	ctx, done, ok := h.logContext(w, r, logLimit(follow))
	if !ok {
		return
	}
	defer done()
	e := eng()
	open, timed := logOpener(e, h.timedLogs(host, e))
	// Opened here, so that a container that cannot be read is an error answer.
	feed := &logFeed{timed: timed, host: host, budget: &logBudget{}, follow: follow, tail: tail, marks: marks}
	options := engine.LogOptions{Follow: follow, Tail: tail}
	if mark, ok := feed.lost(""); ok {
		options = mark.goOn(follow)
	}
	rc, err := open(ctx, id, options)
	if err != nil {
		http.Error(w, "Container logs unavailable", http.StatusBadGateway)
		return
	}
	feed.open = func(context.Context, string, engine.LogOptions) (io.ReadCloser, error) { return rc, nil }
	feed.serve(ctx, w, []logTarget{{ID: id}})
}

type openLog func(ctx context.Context, id string, o engine.LogOptions) (io.ReadCloser, error)

// logOpener reads e's logs, with times where reader can give them.
func logOpener(e engine.Engine, reader engine.TimedLogReader) (open openLog, timed bool) {
	if reader != nil {
		return reader.ReadTimedLogs, true
	}
	return func(ctx context.Context, id string, o engine.LogOptions) (io.ReadCloser, error) {
		return e.ContainerLogs(ctx, id, o.Follow, o.Tail)
	}, false
}

// timedLogs is how to read a log with times on the engine of host, or nil where
// there is none: an older agent ignores what is asked of it.
func (h *logPages) timedLogs(host string, e engine.Engine) engine.TimedLogReader {
	if host != "" {
		if h.fleet == nil {
			return nil
		}
		if of, ok := h.fleet.dir.Get(host); !ok || !hasFeature(of.Description, agentapi.Feature_FEATURE_LOG_TIMES) {
			return nil
		}
	}
	reader, _ := engine.As[engine.TimedLogReader](e)
	return reader
}
