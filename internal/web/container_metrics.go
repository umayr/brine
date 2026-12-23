package web

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/engine"
)

const maxMetricAge = 90 * time.Second

type containerMetricsData struct {
	Unavailable, SampleAvailable, Stale bool
	Runtime, Health, Restarts, When     string
	WhenExact                           string
	CPU, Memory, MemoryLimit, RX, TX    string
}

func (h *Handler) hasContainerMetrics() bool {
	if h.engine != "docker" || h.agent == nil {
		return false
	}
	_, ok := h.agent.Engine().(engine.ContainerMetricsReader)
	return ok
}

func (h *Handler) containerMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.hasContainerMetrics() {
		http.NotFound(w, r)
		return
	}
	data := containerMetricsData{Unavailable: true}
	reader := h.agent.Engine().(engine.ContainerMetricsReader)
	if m, err := reader.ReadContainerMetrics(r.Context(), chi.URLParam(r, "id")); err == nil {
		data = projectContainerMetrics(m, time.Now())
	}
	h.renderPartial(w, r, "container-metrics", data)
}

func projectContainerMetrics(m engine.ContainerMetrics, now time.Time) containerMetricsData {
	d := containerMetricsData{
		SampleAvailable: m.SampleAvailable, Runtime: m.State, Health: "Unavailable", Restarts: "Unavailable",
		CPU: "Unavailable", Memory: metricBytes(m.MemoryUsage), MemoryLimit: metricBytes(m.MemoryLimit),
		RX: metricBytes(m.NetworkRX), TX: metricBytes(m.NetworkTX),
	}
	if d.Runtime == "" {
		d.Runtime = "Unavailable"
	}
	if m.HealthStatus != nil {
		d.Health = *m.HealthStatus
	} else if m.HealthConfigured != nil && !*m.HealthConfigured {
		d.Health = "Not configured"
	}
	if m.RestartCount != nil {
		d.Restarts = strconv.FormatUint(*m.RestartCount, 10)
	}
	if m.CPUPercent != nil {
		d.CPU = fmt.Sprintf("%.2f%%", *m.CPUPercent)
	}
	if !m.SampleAt.IsZero() {
		d.When = m.SampleAt.Format(time.RFC3339Nano)
		d.WhenExact = m.SampleAt.UTC().Format("2006-01-02 15:04:05 UTC")
		d.Stale = now.Sub(m.SampleAt) > maxMetricAge || m.SampleAt.After(now.Add(5*time.Second))
	}
	return d
}

func metricBytes(value *uint64) string {
	if value == nil {
		return "Unavailable"
	}
	// Readable first, then the number the engine reported.
	exact := strconv.FormatUint(*value, 10) + " B"
	if *value < 1024 || *value > math.MaxInt64 {
		return exact
	}
	return formatBytes(int64(*value)) + " (" + exact + ")"
}
