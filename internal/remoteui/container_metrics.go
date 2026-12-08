package remoteui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/umayr/brine/internal/agentclient"
)

const containerMetricsPath = "/remote/container-metrics"

type containerMetricsSession interface {
	ContainerMetrics(context.Context, string) (agentclient.ContainerMetrics, error)
}

type containerMetricsBackend interface {
	ContainerMetrics(context.Context, string, string) (agentclient.ContainerMetrics, error)
}

func (*ReadBackend) ContainerMetrics(ctx context.Context, host, id string) (agentclient.ContainerMetrics, error) {
	s, err := sessionFor(ctx, host)
	if err != nil || !fullID(id) {
		return agentclient.ContainerMetrics{}, errors.New("verified container lease required")
	}
	reader, ok := s.(containerMetricsSession)
	if !ok {
		return agentclient.ContainerMetrics{}, agentclient.ErrContainerMetricsUnsupported
	}
	return reader.ContainerMetrics(ctx, id)
}

func (h *Handler) writeContainerMetrics(ctx context.Context, w http.ResponseWriter, host, id string) {
	b, ok := h.backend.(containerMetricsBackend)
	if !ok {
		http.Error(w, "Container metrics unsupported", http.StatusNotImplemented)
		return
	}
	m, err := b.ContainerMetrics(ctx, host, id)
	if errors.Is(err, agentclient.ErrContainerMetricsUnsupported) {
		http.Error(w, "Container metrics unsupported", http.StatusNotImplemented)
		return
	}
	if err != nil || ctx.Err() != nil || m.ContainerID != id || m.ObservedAt.IsZero() {
		http.Error(w, "Container metrics unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		ObservedAt       string  `json:"observedAt"`
		CPUBasisPoints   *uint64 `json:"cpuBasisPoints"`
		MemoryUsageBytes *string `json:"memoryUsageBytes"`
		NetworkRxBytes   *string `json:"networkRxBytes"`
		NetworkTxBytes   *string `json:"networkTxBytes"`
	}{m.ObservedAt.UTC().Format(time.RFC3339Nano), m.CPUBasisPoints, m.MemoryUsageBytes, m.NetworkRxBytes, m.NetworkTxBytes})
}
