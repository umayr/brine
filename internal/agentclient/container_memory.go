package agentclient

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"slices"
	"time"
)

const containerMemoryCapability = "monitor.container-memory-v1"

var ErrContainerMemoryUnsupported = errors.New("agent does not advertise container memory")

// ContainerMemory contains an agent-verified one-shot sample, not a measure of health.
type ContainerMemory struct {
	ContainerID      string
	ObservedAt       time.Time
	MemoryUsageBytes uint64
}

// ReadContainerMemory uses the signed HTTPS monitor session, without retry or
// fallback. Deploy clients and forwarded Unix clients cannot use it.
func (c *Client) ReadContainerMemory(ctx context.Context, epoch, containerID string) (ContainerMemory, error) {
	raw, id, err := c.readContainerSample(ctx, epoch, containerID, containerMemoryCapability, "/v1/container-memory", ErrContainerMemoryUnsupported)
	if err != nil {
		return ContainerMemory{}, err
	}
	return parseContainerMemory(raw, id, containerID)
}

func (c *Client) readContainerSample(ctx context.Context, epoch, containerID, capability, path string, unsupported error) ([]byte, string, error) {
	if ctx == nil || !fullID(containerID) || c.deployBearer != "" || c.requestGate != nil {
		return nil, "", ErrProtocol
	}
	session, err := c.httpsSession(epoch)
	if err != nil {
		return nil, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	caps, err := c.Capabilities(ctx, epoch)
	if err != nil {
		return nil, "", err
	}
	if !slices.Contains(caps, capability) {
		return nil, "", unsupported
	}
	res, id, err := c.request(ctx, session, path, epoch, struct {
		ContainerID string `json:"containerId"`
	}{containerID})
	if err != nil {
		return nil, "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "application/json" {
		return nil, "", ErrProtocol
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1025))
	if err != nil || len(raw) > 1024 || ctx.Err() != nil || session.Err() != nil {
		c.fail()
		return nil, "", ErrProtocol
	}
	return raw, id, nil
}

func parseContainerMemory(raw []byte, requestID, containerID string) (ContainerMemory, error) {
	data, err := parseEnvelope(raw, requestID, http.StatusOK)
	if err != nil {
		return ContainerMemory{}, err
	}
	var wire struct {
		ContainerID string  `json:"containerId"`
		ObservedAt  string  `json:"observedAt"`
		UsageBytes  *uint64 `json:"memoryUsageBytes"`
	}
	if requireFields(data, reflect.TypeOf(wire)) != nil || decodeStrict(data, &wire) != nil || wire.ContainerID != containerID || wire.UsageBytes == nil || *wire.UsageBytes > 1<<53-1 {
		return ContainerMemory{}, ErrProtocol
	}
	observed, err := time.Parse(time.RFC3339Nano, wire.ObservedAt)
	if err != nil || observed.IsZero() || observed.UTC().Format(time.RFC3339Nano) != wire.ObservedAt {
		return ContainerMemory{}, ErrProtocol
	}
	return ContainerMemory{ContainerID: containerID, ObservedAt: observed, MemoryUsageBytes: *wire.UsageBytes}, nil
}
