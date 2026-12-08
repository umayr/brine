package remoteui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/umayr/brine/internal/agentclient"
)

const containerMemoryPath = "/remote/container-memory"

type containerMemorySession interface {
	ContainerMemory(context.Context, string) (agentclient.ContainerMemory, error)
}

type containerMemoryBackend interface {
	ContainerMemory(context.Context, string, string) (agentclient.ContainerMemory, error)
}

func (*ReadBackend) ContainerMemory(ctx context.Context, host, id string) (agentclient.ContainerMemory, error) {
	s, err := sessionFor(ctx, host)
	if err != nil || !fullID(id) {
		return agentclient.ContainerMemory{}, errors.New("verified container lease required")
	}
	reader, ok := s.(containerMemorySession)
	if !ok {
		return agentclient.ContainerMemory{}, agentclient.ErrContainerMemoryUnsupported
	}
	return reader.ContainerMemory(ctx, id)
}

func (h *Handler) writeContainerMemory(ctx context.Context, w http.ResponseWriter, host, id string) {
	b, ok := h.backend.(containerMemoryBackend)
	if !ok {
		http.Error(w, "Container memory unsupported", http.StatusNotImplemented)
		return
	}
	m, err := b.ContainerMemory(ctx, host, id)
	if errors.Is(err, agentclient.ErrContainerMemoryUnsupported) {
		http.Error(w, "Container memory unsupported", http.StatusNotImplemented)
		return
	}
	if err != nil || ctx.Err() != nil || m.ContainerID != id || m.ObservedAt.IsZero() || m.MemoryUsageBytes > 1<<53-1 {
		http.Error(w, "Container memory unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Bytes      uint64 `json:"memoryUsageBytes"`
		ObservedAt string `json:"observedAt"`
	}{m.MemoryUsageBytes, m.ObservedAt.UTC().Format(time.RFC3339Nano)})
}
