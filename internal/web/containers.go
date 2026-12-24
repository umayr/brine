package web

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
)

func (h *Handler) containerList(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.scoped(w, r); !ok {
		return
	}
	data := &containerListData{pageData: pageData{Page: "containers"}}
	if h.groupsOn(r) && !h.containerGroupsPage(w, r, data) {
		return
	}
	h.render(w, r, "containers/index.html", data)
}

// shownLabels is c as r's role may read it: below deployer, label names only.
func shownLabels(r *http.Request, c *engine.ContainerInfo) *engine.ContainerInfo {
	if auth.SeesValues(r) {
		return c
	}
	named := c.LabelNames()
	return &named
}

func (h *Handler) containerDetail(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	c, err := h.agent.Engine().InspectContainer(r.Context(), id)
	if err != nil {
		http.Error(w, "Container not found", http.StatusNotFound)
		return
	}
	attachRestarts(r.Context(), h.agent.Engine(), c)
	h.render(w, r, "containers/detail.html", &containerDetailData{
		pageData:         pageData{Page: "containers", ParentHref: "/containers"},
		Crumbs:           []Crumb{{Label: "Containers", Href: "/containers"}, {Label: c.Name}},
		Container:        shownLabels(r, c),
		MetricsAvailable: h.hasContainerMetrics(),
		ConsoleAvailable: h.consoleShown(r, "") && engine.ConsoleCandidate(c),
	})
}

// --- HTMX partials ---

func (h *Handler) containerRows(w http.ResponseWriter, r *http.Request) {
	containers, err := h.agent.Engine().ListContainers(r.Context())
	if err != nil {
		h.renderPartial(w, r, "container-list-error", err.Error())
		return
	}
	tree := containerTree(localGroupID, h.machineName(r.Context()), containers, h.brineStacks(), false)
	tree.offerBring(mayOf(r))
	h.renderPartial(w, r, "container-tree", tree)
}

// managedContainerAction routes a Dill-associated container's lifecycle action
// through Dill for its one service. It reports whether the request was handled;
// unmanaged containers and explicit emergency stops use the engine directly.
func (h *Handler) managedContainerAction(w http.ResponseWriter, r *http.Request, id, action string) bool {
	if action == "stop" && r.PostFormValue("emergency") == "1" {
		audit.NoteOption(r.Context(), "emergency")
		if !auth.OwnerAct(r.Context()) {
			http.Error(w, "Only an owner may make an emergency stop", http.StatusForbidden)
			return true
		}
		if c, err := h.agent.Engine().InspectContainer(r.Context(), id); err == nil && c != nil && engine.DillAssociated(c) {
			slog.Warn("emergency stop of Dill-managed container bypasses Dill", "container", c.ID, "stack", c.Labels["dill.stack"], "service", c.Labels["dill.service"], "actor", auth.Identity(r))
		}
		return false
	}
	t, err := agent.ResolveManagedService(r.Context(), h.agent, h.store, id)
	if err == nil && t == nil {
		return false
	}
	var refusal *agent.ManagedRefusal
	switch {
	case err == nil && h.localDeployOn():
		h.agentServiceAction(w, r, id, t, action)
	case err == nil:
		http.Error(w, h.localDeploysOffReason()+". No action was taken.", http.StatusServiceUnavailable)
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
func (h *Handler) agentServiceAction(w http.ResponseWriter, r *http.Request, id string, t *agent.ManagedService, action string) {
	stack, err := h.store.Get(t.Stack)
	if err != nil {
		http.Error(w, "Owning stack is not registered in Brine; no action was taken", http.StatusConflict)
		return
	}
	if host, _ := h.deployHost(stack); host != hostdeploy.LocalHost {
		http.Error(w, "Owning stack deploys to a host, not Brine's own; no action was taken", http.StatusConflict)
		return
	}
	ctx, cancel := httpx.Detached(r.Context(), h.deployTimeout)
	defer cancel()
	rec, refusal := h.serviceRun(ctx, r, t.Stack, t.Service, action)
	if refusal != "" {
		http.Error(w, refusal, http.StatusConflict)
		return
	}
	switch {
	case rec != nil && rec.Final() && rec.Outcome == hostdeploy.OutcomeSucceeded:
		h.renderContainerRow(w, r, id)
	case rec != nil && rec.Final():
		http.Error(w, "Dill "+action+" of "+t.Service+" ended "+rec.Outcome+"; open the stack's History for the reason", http.StatusBadGateway)
	default:
		http.Error(w, "Dill "+action+" outcome could not be confirmed; the displayed state may be stale. Open the stack's History before retrying", http.StatusBadGateway)
	}
}

func (h *Handler) containerStart(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if h.managedContainerAction(w, r, id, "start") {
		return
	}
	if err := h.agent.Engine().StartContainer(r.Context(), id); err != nil {
		http.Error(w, "Container action could not be confirmed", http.StatusBadGateway)
		return
	}
	h.renderContainerRow(w, r, id)
}

func (h *Handler) containerStop(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if h.managedContainerAction(w, r, id, "stop") {
		return
	}
	if err := h.agent.Engine().StopContainer(r.Context(), id); err != nil {
		http.Error(w, "Container action could not be confirmed", http.StatusBadGateway)
		return
	}
	h.renderContainerRow(w, r, id)
}

func (h *Handler) containerRestart(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if h.managedContainerAction(w, r, id, "restart") {
		return
	}
	if err := h.agent.Engine().RestartContainer(r.Context(), id); err != nil {
		http.Error(w, "Container action could not be confirmed", http.StatusBadGateway)
		return
	}
	h.renderContainerRow(w, r, id)
}

func (h *Handler) renderContainerRow(w http.ResponseWriter, r *http.Request, id string) {
	c, err := h.agent.Engine().InspectContainer(r.Context(), id)
	if err != nil {
		http.Error(w, "Container action could not be confirmed", http.StatusBadGateway)
		return
	}
	h.renderChanged(w, r, c)
}

// renderChanged answers a change to a container: its state for the container's
// own page, which asks for it, and nothing for a list, which reads itself again.
func (h *Handler) renderChanged(w http.ResponseWriter, r *http.Request, c *engine.ContainerInfo) {
	if r.URL.Query().Get("view") == "state" {
		h.renderPartial(w, r, "container-state", c)
	}
}

// attachRestarts fills in one container's restart count, where it is reported.
func attachRestarts(ctx context.Context, eng engine.Engine, c *engine.ContainerInfo) {
	row := []engine.ContainerInfo{*c}
	engine.AttachRestartCounts(ctx, eng, row)
	*c = row[0]
}

// containerLogsSSE streams container logs as Server-Sent Events.
func (h *Handler) containerLogsSSE(w http.ResponseWriter, r *http.Request) {
	h.streamContainerLogs(w, r, func() engine.Engine { return h.agent.Engine() }, chi.URLParam(r, "id"))
}

// streamContainerLogs streams one container's logs from an engine, this host's
// or a paired host's. The tail is 1 to 1000 for both: a paired host's agent
// refuses "all of it".
func (h *Handler) streamContainerLogs(w http.ResponseWriter, r *http.Request, eng func() engine.Engine, id string) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		http.Error(w, "invalid log options", http.StatusBadRequest)
		return
	}
	tail := 100
	if values, present := query["tail"]; present {
		if len(values) != 1 {
			http.Error(w, "tail must be between 1 and 1000", http.StatusBadRequest)
			return
		}
		n, err := strconv.Atoi(values[0])
		if err != nil || n < 1 || n > 1000 {
			http.Error(w, "tail must be between 1 and 1000", http.StatusBadRequest)
			return
		}
		tail = n
	}

	follow := true
	if values, present := query["follow"]; present {
		if len(values) != 1 || (values[0] != "0" && values[0] != "1") {
			http.Error(w, "follow must be 0 or 1", http.StatusBadRequest)
			return
		}
		follow = values[0] == "1"
	}
	ctx := r.Context()
	if auth.CookieAuthenticated(r) {
		live, release, ok := h.auth.SessionContext(r)
		if !ok {
			http.Error(w, "Log session unavailable", http.StatusForbidden)
			return
		}
		defer release()
		ctx = live
	}
	limit := 15 * time.Second
	if follow {
		limit = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	rc, err := eng().ContainerLogs(ctx, id, follow, tail)
	if err != nil {
		http.Error(w, "Container logs unavailable", http.StatusBadGateway)
		return
	}
	defer rc.Close()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, canFlush := w.(http.Flusher)
	if canFlush {
		flusher.Flush()
	}

	streamContainerLogs(w, rc, flusher, canFlush)
}

func streamContainerLogs(w http.ResponseWriter, rc io.Reader, flusher http.Flusher, canFlush bool) {
	scanner := bufio.NewScanner(rc)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		// Each SSE message is a <div> appended to the log container
		if _, err := fmt.Fprintf(w, "data: <div class=\"log-line\">%s</div>\n\n", html.EscapeString(line)); err != nil {
			return
		}
		if canFlush {
			flusher.Flush()
		}
	}
	if scanner.Err() != nil {
		fmt.Fprint(w, "event: stream-error\ndata: Log stream failed. Reload to try again.\n\n")
	} else {
		fmt.Fprint(w, "event: done\ndata: Stream ended.\n\n")
	}
	if canFlush {
		flusher.Flush()
	}
}
