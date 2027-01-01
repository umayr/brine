package api

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/containerd/errdefs"
	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
)

type containerHandler struct {
	*API
}

func (h *containerHandler) list(w http.ResponseWriter, r *http.Request) {
	rm, ok := h.paired.pairedHost(w, r)
	if !ok {
		return
	}
	if rm != nil {
		h.paired.listContainers(w, r, rm)
		return
	}
	containers, err := h.readContainers(r.Context(), hostdeploy.LocalHost)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Container inventory unavailable; check the local container engine and retry")
		return
	}
	// As a paired host's agent sends them with its containers.
	engine.AttachRestartCounts(r.Context(), h.Agent.Engine(), containers)
	writeJSON(w, http.StatusOK, shown(r, h.marked("", containers)))
}

func (h *containerHandler) get(w http.ResponseWriter, r *http.Request) {
	rm, ok := h.paired.pairedHost(w, r)
	if !ok {
		return
	}
	if rm != nil {
		h.paired.inspectContainer(w, r, rm, chi.URLParam(r, "id"))
		return
	}
	id := chi.URLParam(r, "id")
	c, err := h.Agent.Engine().InspectContainer(r.Context(), id)
	if err != nil {
		if errdefs.IsNotFound(err) {
			writeError(w, http.StatusNotFound, "Container not found")
		} else {
			writeError(w, http.StatusBadGateway, "Container inspection unavailable; check the local container engine and retry")
		}
		return
	}
	writeJSON(w, http.StatusOK, shownOne(r, &h.marked("", []engine.ContainerInfo{*c})[0]))
}

// managed routes a Dill-associated container's lifecycle action through the
// Dill runner for its one service. It reports whether the request was handled;
// unmanaged containers (and explicit emergency stops) fall through to the engine.
func (h *containerHandler) managed(w http.ResponseWriter, r *http.Request, id, action, done string) bool {
	// Before anything else: neither Dill nor the engine may take Brine away.
	if action != "start" {
		switch err := engine.RefuseOwn(r.Context(), h.Agent.Engine(), id); {
		case errors.Is(err, engine.ErrOwnContainer):
			writeError(w, http.StatusConflict, err.Error())
			return true
		case err != nil:
			writeError(w, http.StatusBadGateway, "Container inspection unavailable; check the local container engine and retry")
			return true
		}
	}
	if action == "stop" && r.URL.Query().Get("emergency") == "true" {
		if !auth.OwnerAct(r.Context()) {
			writeError(w, http.StatusForbidden, "only an owner may make an emergency stop")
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
	case errors.Is(err, agent.ErrInspectUnavailable):
		writeError(w, http.StatusBadGateway, "Container inspection unavailable; check the local container engine and retry")
		return true
	case errors.As(err, &refusal):
		writeError(w, http.StatusConflict, refusal.Message)
		return true
	case err != nil:
		writeError(w, http.StatusBadGateway, "Dill "+action+" failed; check the stack and retry")
		return true
	}
	// Brine's own agent plans and applies the action for this one service, as the
	// stack's actions run; what a person would have to review is refused.
	stack, err := h.Stacks.Find("", t.Stack)
	if err != nil {
		writeError(w, http.StatusConflict, "Owning stack is not registered in Brine; no action was taken")
		return true
	}
	if stack.Host != "" {
		writeError(w, http.StatusConflict, "Owning stack deploys to a host, not Brine's own; no action was taken")
		return true
	}
	if h.refuseUnreachable(w, stack) {
		return true
	}
	run := h.runService(readAgreement(w, r), stack.ID, action, t.Service)
	serviceRunResponse(w, run, action, t.Service, done)
	return true
}

// serviceRunResponse answers one Dill service's start, stop or restart, as the
// agent or a paired host reported it.
func serviceRunResponse(w http.ResponseWriter, run HostRun, action, service, done string) {
	switch {
	case run.Held != nil:
		writeHeld(w, action+" of "+service, run.Held)
	case run.Refused != "":
		writeError(w, hostRefusalStatus(run.Refused), refusalText(action+" of "+service+" was refused", run.Refused, run.Words, "Nothing was sent."))
	case run.Outcome == "success":
		writeJSON(w, http.StatusOK, map[string]string{"status": done, "request": run.RequestID})
	case run.Outcome == "failure":
		writeError(w, http.StatusBadGateway, "Dill "+action+" of "+service+" failed ("+run.Reason+"); open the stack's History for the reason")
	default:
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "unknown", "request": run.RequestID, "error": "Dill " + action + " outcome could not be confirmed; inspect the stack before retrying"})
	}
}

// hostServiceRun starts or restarts a Dill-managed container on a paired host
// through the reviewed path for its one service, as the host's page does. It
// answers only when the labels are whole and the stack Brine has for them
// deploys to this very host; otherwise it reports false and the container stays
// Dill's. The host's read and the agent's answer decide the rest.
func (h *containerHandler) hostServiceRun(w http.ResponseWriter, r *http.Request, rm *remote, c *engine.ContainerInfo, verb, done string) bool {
	if verb != "start" && verb != "restart" {
		return false
	}
	stackName, service, ok := dillServiceLabels(c)
	if !ok {
		return false
	}
	st, err := h.Stacks.Find(rm.host.ID, stackName)
	if err != nil || st == nil || st.Name != stackName || st.Host != rm.host.ID {
		return false
	}
	run := h.runService(readAgreement(w, r), st.ID, verb, service)
	serviceRunResponse(w, run, verb, service, done)
	return true
}

// dillServiceLabels returns the stack and service a Dill-managed container's
// labels name, when they are whole and agree with each other and the container
// is not secret-enabled. Such a container is never offered a change through
// Brine's agent otherwise.
func dillServiceLabels(c *engine.ContainerInfo) (stack, service string, ok bool) {
	if _, secret := c.Labels["dill.secret-enabled"]; secret {
		return "", "", false
	}
	stack, service = c.Labels["dill.stack"], c.Labels["dill.service"]
	if c.Labels["dill.managed"] != "true" || stack == "" || c.Stack != stack || !dill.ValidService(service) {
		return "", "", false
	}
	return stack, service, true
}

func (h *containerHandler) start(w http.ResponseWriter, r *http.Request) {
	rm, ok := h.paired.pairedHost(w, r)
	if !ok {
		return
	}
	if rm != nil {
		h.paired.changeContainer(w, r, rm, chi.URLParam(r, "id"), "start", "started", h.hostServiceRun)
		return
	}
	id := chi.URLParam(r, "id")
	if h.managed(w, r, id, "start", "started") {
		return
	}
	if err := h.Agent.Engine().StartContainer(r.Context(), id); err != nil {
		msg := "Container start failed; check the container state before retrying"
		switch {
		case errors.Is(err, engine.ErrCheckedUpRequired):
			msg = engine.ErrCheckedUpRequired.Error()
		}
		writeError(w, http.StatusInternalServerError, msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "started"})
}

func (h *containerHandler) stop(w http.ResponseWriter, r *http.Request) {
	rm, ok := h.paired.pairedHost(w, r)
	if !ok {
		return
	}
	if rm != nil {
		h.paired.changeContainer(w, r, rm, chi.URLParam(r, "id"), "stop", "stopped", nil)
		return
	}
	id := chi.URLParam(r, "id")
	if h.managed(w, r, id, "stop", "stopped") {
		return
	}
	if err := h.Agent.Engine().StopContainer(r.Context(), id); err != nil {
		msg := "Container stop failed; check the container state before retrying"
		writeError(w, http.StatusInternalServerError, msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "stopped"})
}

func (h *containerHandler) restart(w http.ResponseWriter, r *http.Request) {
	rm, ok := h.paired.pairedHost(w, r)
	if !ok {
		return
	}
	if rm != nil {
		h.paired.changeContainer(w, r, rm, chi.URLParam(r, "id"), "restart", "restarted", h.hostServiceRun)
		return
	}
	id := chi.URLParam(r, "id")
	if h.managed(w, r, id, "restart", "restarted") {
		return
	}
	if err := h.Agent.Engine().RestartContainer(r.Context(), id); err != nil {
		msg := "Container restart failed; check the container state before retrying"
		if errors.Is(err, engine.ErrCheckedUpRequired) {
			msg = engine.ErrCheckedUpRequired.Error()
		}
		writeError(w, http.StatusInternalServerError, msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "restarted"})
}

// logs streams container logs as Server-Sent Events.
// Each log line is emitted as: data: <line>\n\n
func (h *containerHandler) logs(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")

	follow, tail := logOptions(r)
	rm, ok := h.paired.pairedHost(w, r)
	if !ok {
		return
	}
	if rm != nil {
		h.paired.containerLogs(w, r, rm, id, follow, tail)
		return
	}
	localLogs(w, r, h.Agent.Engine(), id, follow, tail)
}

// logOptions are the follow and tail of a request for logs.
func logOptions(r *http.Request) (follow bool, tail int) {
	tail = 100
	if n, err := strconv.Atoi(r.URL.Query().Get("tail")); err == nil {
		tail = n
	}
	return r.URL.Query().Get("follow") == "true", tail
}

// localLogs streams the logs of a container on this machine.
func localLogs(w http.ResponseWriter, r *http.Request, eng engine.Engine, id string, follow bool, tail int) {
	rc, err := eng.ContainerLogs(r.Context(), id, follow, tail)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Container logs unavailable; check the container and local engine, then retry")
		return
	}
	defer rc.Close()
	streamLogs(w, rc, "Log stream incomplete; check the local container engine and retry")
}

// streamLogs sends each line as an event, then a done event that says whether
// the stream ended or broke.
func streamLogs(w http.ResponseWriter, rc io.Reader, incomplete string) {
	// The engine adapter has already demultiplexed stdout/stderr.
	terminal := "stream ended"
	if err := streamLines(w, rc, func([]byte) {}); err != nil {
		terminal = incomplete
	}
	fmt.Fprintf(w, "event: done\ndata: %s\n\n", terminal)
}

// streamLines sends each line of rc as an event. A line may hold a carriage
// return, which ends a line of an event too: what follows it is sent as more of
// the same event, so that it cannot pass for one of Brine's. A line longer than
// the scanner holds is sent in pieces. Each is given to seen as well.
func streamLines(w http.ResponseWriter, rc io.Reader, seen func(line []byte)) error {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, canFlush := w.(http.Flusher)
	scanner := bufio.NewScanner(rc)
	scanner.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		n, line, err := bufio.ScanLines(data, atEOF)
		if n == 0 && len(data) == bufio.MaxScanTokenSize {
			return len(data), data, nil
		}
		return n, line, err
	})
	for scanner.Scan() {
		seen(scanner.Bytes())
		fmt.Fprintf(w, "data: %s\n\n", strings.ReplaceAll(scanner.Text(), "\r", "\ndata: "))
		if canFlush {
			flusher.Flush()
		}
	}
	return scanner.Err()
}
