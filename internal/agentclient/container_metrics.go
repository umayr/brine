package agentclient

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"time"
)

const containerMetricsCapability = "monitor.container-metrics-v1"

var ErrContainerMetricsUnsupported = errors.New("agent does not advertise container metrics")

// ContainerMetrics is a single observation, not a health measure. A nil field
// is unavailable; byte counters stay decimal strings for lossless display.
type ContainerMetrics struct {
	ContainerID      string
	ObservedAt       time.Time
	CPUBasisPoints   *uint64
	MemoryUsageBytes *string
	NetworkRxBytes   *string
	NetworkTxBytes   *string
}

// ReadContainerMetrics uses only the signed HTTPS monitor session. It doesn't
// retry or substitute a memory sample when this capability is absent.
func (c *Client) ReadContainerMetrics(ctx context.Context, epoch, containerID string) (ContainerMetrics, error) {
	raw, id, err := c.readContainerSample(ctx, epoch, containerID, containerMetricsCapability, "/v1/container-metrics", ErrContainerMetricsUnsupported)
	if err != nil {
		return ContainerMetrics{}, err
	}
	return parseContainerMetrics(raw, id, containerID)
}

func parseContainerMetrics(raw []byte, requestID, containerID string) (ContainerMetrics, error) {
	data, err := parseEnvelope(raw, requestID, http.StatusOK)
	if err != nil {
		return ContainerMetrics{}, err
	}
	var wire struct {
		ContainerID      string  `json:"containerId"`
		ObservedAt       string  `json:"observedAt"`
		CPUBasisPoints   *uint64 `json:"cpuBasisPoints"`
		MemoryUsageBytes *string `json:"memoryUsageBytes"`
		NetworkRxBytes   *string `json:"networkRxBytes"`
		NetworkTxBytes   *string `json:"networkTxBytes"`
	}
	if requireFields(data, reflect.TypeOf(wire)) != nil || decodeStrict(data, &wire) != nil || wire.ContainerID != containerID || !fullID(containerID) {
		return ContainerMetrics{}, ErrProtocol
	}
	observed, err := time.Parse(time.RFC3339Nano, wire.ObservedAt)
	if err != nil || observed.IsZero() || observed.UTC().Format(time.RFC3339Nano) != wire.ObservedAt || wire.CPUBasisPoints != nil && *wire.CPUBasisPoints > 1<<53-1 {
		return ContainerMetrics{}, ErrProtocol
	}
	for _, value := range []*string{wire.MemoryUsageBytes, wire.NetworkRxBytes, wire.NetworkTxBytes} {
		if value == nil {
			continue
		}
		n, err := strconv.ParseUint(*value, 10, 64)
		if err != nil || strconv.FormatUint(n, 10) != *value {
			return ContainerMetrics{}, ErrProtocol
		}
	}
	return ContainerMetrics{ContainerID: containerID, ObservedAt: observed, CPUBasisPoints: wire.CPUBasisPoints,
		MemoryUsageBytes: wire.MemoryUsageBytes, NetworkRxBytes: wire.NetworkRxBytes, NetworkTxBytes: wire.NetworkTxBytes}, nil
}
