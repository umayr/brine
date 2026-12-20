package api

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/containerd/errdefs"
	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

type containerHandler struct {
	agent         agent.Agent
	store         store.StackStore
	deployTimeout time.Duration
	hosts         *pairedHosts
	// stacks reaches the owning stack's host for a Dill-managed container.
	stacks *stackHandler
}

func (h *containerHandler) list(w http.ResponseWriter, r *http.Request) {
	rm, ok := h.hosts.pairedHost(w, r)
	if !ok {
		return
	}
	if rm != nil {
		h.hosts.listContainers(w, r, rm)
		return
	}
	containers, err := h.agent.Engine().ListContainers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Container inventory unavailable; check the local container engine and retry")
		return
	}
	writeJSON(w, http.StatusOK, containers)
}

func (h *containerHandler) get(w http.ResponseWriter, r *http.Request) {
	rm, ok := h.hosts.pairedHost(w, r)
	if !ok {
		return
	}
	if rm != nil {
		h.hosts.inspectContainer(w, r, rm, chi.URLParam(r, "id"))
		return
	}
	id := chi.URLParam(r, "id")
	c, err := h.agent.Engine().InspectContainer(r.Context(), id)
	if err != nil {
		if errdefs.IsNotFound(err) {
			writeError(w, http.StatusNotFound, "Container not found")
		} else {
			writeError(w, http.StatusBadGateway, "Container inspection unavailable; check the local container engine and retry")
		}
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// managed routes a Dill-associated container's lifecycle action through the
// Dill runner for its one service. It reports whether the request was handled;
// unmanaged containers (and explicit emergency stops) fall through to the engine.
func (h *containerHandler) managed(w http.ResponseWriter, r *http.Request, id, action, done string) bool {
	if action == "stop" && r.URL.Query().Get("emergency") == "true" {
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
	stack, err := h.store.Get(t.Stack)
	if err != nil {
		writeError(w, http.StatusConflict, "Owning stack is not registered in Brine; no action was taken")
		return true
	}
	if stack.Host != "" {
		writeError(w, http.StatusConflict, "Owning stack deploys to a host, not this machine; no action was taken")
		return true
	}
	if h.stacks == nil || h.stacks.refuseUnreachable(w, stack) {
		if h.stacks == nil {
			writeError(w, http.StatusServiceUnavailable, "Brine's own agent is not running; no action was taken")
		}
		return true
	}
	ctx, cancel := httpx.Detached(r.Context(), h.deployTimeout)
	defer cancel()
	run := h.stacks.hosts.RunService(r.WithContext(ctx), t.Stack, auth.Identity(r), action, t.Service)
	switch {
	case run.Refused != "":
		writeError(w, hostRefusalStatus(run.Refused), fmt.Sprintf("%s of %s was refused (%s). Nothing was sent.", action, t.Service, run.Refused))
	case run.Outcome == "success":
		writeJSON(w, http.StatusOK, map[string]string{"status": done, "request": run.RequestID})
	case run.Outcome == "failure":
		writeError(w, http.StatusBadGateway, "Dill "+action+" of "+t.Service+" failed ("+run.Reason+"); open the stack's History for the reason")
	default:
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "unknown", "request": run.RequestID, "error": "Dill " + action + " outcome could not be confirmed; inspect the stack before retrying"})
	}
	return true
}

func (h *containerHandler) start(w http.ResponseWriter, r *http.Request) {
	rm, ok := h.hosts.pairedHost(w, r)
	if !ok {
		return
	}
	if rm != nil {
		h.hosts.changeContainer(w, r, rm, chi.URLParam(r, "id"), "start", "started")
		return
	}
	id := chi.URLParam(r, "id")
	if h.managed(w, r, id, "start", "started") {
		return
	}
	if err := h.agent.Engine().StartContainer(r.Context(), id); err != nil {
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
	rm, ok := h.hosts.pairedHost(w, r)
	if !ok {
		return
	}
	if rm != nil {
		h.hosts.changeContainer(w, r, rm, chi.URLParam(r, "id"), "stop", "stopped")
		return
	}
	id := chi.URLParam(r, "id")
	if h.managed(w, r, id, "stop", "stopped") {
		return
	}
	if err := h.agent.Engine().StopContainer(r.Context(), id); err != nil {
		msg := "Container stop failed; check the container state before retrying"
		writeError(w, http.StatusInternalServerError, msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "stopped"})
}

func (h *containerHandler) restart(w http.ResponseWriter, r *http.Request) {
	rm, ok := h.hosts.pairedHost(w, r)
	if !ok {
		return
	}
	if rm != nil {
		h.hosts.changeContainer(w, r, rm, chi.URLParam(r, "id"), "restart", "restarted")
		return
	}
	id := chi.URLParam(r, "id")
	if h.managed(w, r, id, "restart", "restarted") {
		return
	}
	if err := h.agent.Engine().RestartContainer(r.Context(), id); err != nil {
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

	follow := r.URL.Query().Get("follow") == "true"
	tail := 100
	if t := r.URL.Query().Get("tail"); t != "" {
		if n, err := strconv.Atoi(t); err == nil {
			tail = n
		}
	}

	rm, ok := h.hosts.pairedHost(w, r)
	if !ok {
		return
	}
	if rm != nil {
		h.hosts.containerLogs(w, r, rm, id, follow, tail)
		return
	}
	rc, err := h.agent.Engine().ContainerLogs(r.Context(), id, follow, tail)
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

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, canFlush := w.(http.Flusher)

	// The engine adapter has already demultiplexed stdout/stderr.
	scanner := bufio.NewScanner(rc)
	for scanner.Scan() {
		line := scanner.Text()
		fmt.Fprintf(w, "data: %s\n\n", line)
		if canFlush {
			flusher.Flush()
		}
	}
	terminal := "stream ended"
	if scanner.Err() != nil {
		terminal = incomplete
	}
	fmt.Fprintf(w, "event: done\ndata: %s\n\n", terminal)
	if canFlush {
		flusher.Flush()
	}
}
