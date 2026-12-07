package web

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/engine"
)

func (h *Handler) containerList(w http.ResponseWriter, r *http.Request) {
	h.render(w, r, "containers/index.html", &containerListData{
		pageData: pageData{Page: "containers"},
	})
}

func (h *Handler) containerDetail(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	c, err := h.agent.Engine().InspectContainer(r.Context(), id)
	if err != nil {
		http.Error(w, "Container not found", http.StatusNotFound)
		return
	}
	h.render(w, r, "containers/detail.html", &containerDetailData{
		pageData:         pageData{Page: "containers"},
		Container:        c,
		MetricsAvailable: h.hasContainerMetrics(),
		ConsoleAvailable: h.localConsole != nil && h.localConsole.ctx.Err() == nil && r.Host == h.localConsole.host && engine.ConsoleCandidate(c),
	})
}

// --- HTMX partials ---

func (h *Handler) containerRows(w http.ResponseWriter, r *http.Request) {
	containers, err := h.agent.Engine().ListContainers(r.Context())
	if err != nil {
		h.renderPartial(w, r, "container-list-error", err.Error())
		return
	}
	h.renderPartial(w, r, "container-rows", containers)
}

func (h *Handler) containerStart(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := h.agent.Engine().StartContainer(r.Context(), id); err != nil {
		if errors.Is(err, engine.ErrManagedStart) {
			http.Error(w, engine.ErrManagedStart.Error(), http.StatusConflict)
			return
		}
		http.Error(w, "Container action could not be confirmed", http.StatusBadGateway)
		return
	}
	h.renderContainerRow(w, r, id)
}

func (h *Handler) containerStop(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := h.agent.Engine().StopContainer(r.Context(), id); err != nil {
		http.Error(w, "Container action could not be confirmed", http.StatusBadGateway)
		return
	}
	h.renderContainerRow(w, r, id)
}

func (h *Handler) containerRestart(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := h.agent.Engine().RestartContainer(r.Context(), id); err != nil {
		if errors.Is(err, engine.ErrManagedRestart) {
			http.Error(w, engine.ErrManagedRestart.Error(), http.StatusConflict)
			return
		}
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
	if r.URL.Query().Get("view") == "state" {
		h.renderPartial(w, r, "container-state", c)
		return
	}
	// Render a single row as a slice of one
	h.renderPartial(w, r, "container-rows", []engine.ContainerInfo{*c})
}

// containerLogsSSE streams container logs as Server-Sent Events.
func (h *Handler) containerLogsSSE(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")

	tail := 100
	if values, present := r.URL.Query()["tail"]; present {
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

	rc, err := h.agent.Engine().ContainerLogs(r.Context(), id, true, tail)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rc.Close()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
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
		fmt.Fprintf(w, "data: <div class=\"log-line\">%s</div>\n\n", escapeHTML(line))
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

func escapeHTML(s string) string {
	r := ""
	for _, c := range s {
		switch c {
		case '<':
			r += "&lt;"
		case '>':
			r += "&gt;"
		case '&':
			r += "&amp;"
		default:
			r += string(c)
		}
	}
	return r
}
