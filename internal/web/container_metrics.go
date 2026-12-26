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
	Unavailable, Stale bool
	// Measures are the figures the engine reported, and no others.
	Measures []containerMeasure
	When     hostStamp
}

type containerMeasure struct{ Name, Value, Exact string }

func (h *containerPages) hasContainerMetrics() bool {
	return engine.Offers[engine.ContainerMetricsReader](h.Agent.Engine())
}

func (h *containerPages) containerMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.hasContainerMetrics() {
		http.NotFound(w, r)
		return
	}
	data := containerMetricsData{Unavailable: true}
	reader := h.Agent.Engine().(engine.ContainerMetricsReader)
	if m, err := reader.ReadContainerMetrics(r.Context(), chi.URLParam(r, "id")); err == nil {
		data = projectContainerMetrics(m, time.Now())
	}
	h.render(w, "container-metrics", data)
}

func projectContainerMetrics(m engine.ContainerMetrics, now time.Time) containerMetricsData {
	var d containerMetricsData
	add := func(name string, value *uint64) {
		if value == nil {
			return
		}
		// Readable first, then the number the engine reported.
		exact := strconv.FormatUint(*value, 10) + " B"
		m := containerMeasure{name, exact, ""}
		if *value >= 1024 && *value <= math.MaxInt64 {
			m.Value, m.Exact = formatBytes(int64(*value)), exact
		}
		d.Measures = append(d.Measures, m)
	}
	if m.CPUPercent != nil {
		d.Measures = append(d.Measures, containerMeasure{"CPU", fmt.Sprintf("%.2f%%", *m.CPUPercent), ""})
	}
	add("Memory", m.MemoryUsage)
	add("Limit", m.MemoryLimit)
	add("Received", m.NetworkRX)
	add("Sent", m.NetworkTX)
	if when, ok := hostStampOf(m.SampleAt); ok {
		d.When = when
		d.Stale = now.Sub(m.SampleAt) > maxMetricAge || m.SampleAt.After(now.Add(5*time.Second))
	}
	return d
}
