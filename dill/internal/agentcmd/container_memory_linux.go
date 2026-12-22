//go:build linux

package agentcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"sync/atomic"
	"time"

	"github.com/umayr/brine/dill/internal/hostagent"
)

const memoryUpstreamLimit = 2 << 20

var (
	memoryID             = regexp.MustCompile(`^[0-9a-f]{64}$`)
	errMemoryUnavailable = errors.New("container memory unavailable")
	errMemoryBinding     = hostagent.ErrMemoryBinding
	errMemoryNotFound    = hostagent.ErrNotFound
	errMemoryLimit       = hostagent.ErrMemoryLimit
)

type containerMemory = hostagent.ContainerMemory

func configureMonitorMemory(c *hostagent.Config, socket string) {
	if c.EngineKind == "docker" {
		daemonID := c.DaemonID
		c.ContainerMemory = func(ctx context.Context, id string) (hostagent.ContainerMemory, error) {
			return observeContainerMemory(ctx, socket, daemonID, id)
		}
		c.ContainerMetrics = func(ctx context.Context, id string) (hostagent.ContainerMetrics, error) {
			return observeContainerMetrics(ctx, socket, daemonID, id)
		}
	}
}

func observeContainerMemory(ctx context.Context, socket, daemonID, id string) (containerMemory, error) {
	return observeContainerStats(ctx, socket, daemonID, id, func(read time.Time, body json.RawMessage) (containerMemory, error) {
		var stats struct {
			Memory struct {
				Usage *uint64 `json:"usage"`
			} `json:"memory_stats"`
		}
		if json.Unmarshal(body, &stats) != nil || stats.Memory.Usage == nil {
			return containerMemory{}, errMemoryUnavailable
		}
		return containerMemory{ObservedAt: read, UsageBytes: *stats.Memory.Usage}, nil
	})
}

func observeContainerMetrics(ctx context.Context, socket, daemonID, id string) (hostagent.ContainerMetrics, error) {
	return observeContainerStats(ctx, socket, daemonID, id, func(read time.Time, body json.RawMessage) (hostagent.ContainerMetrics, error) {
		return hostagent.ContainerMetrics{ObservedAt: read, ContainerMetricValues: projectContainerMetricValues(body)}, nil
	})
}

// observeContainerStats qualifies all reads on a single Unix connection. The
// atomic gate rejects any attempt to reconnect after a closed connection.
func observeContainerStats[T any](ctx context.Context, socket, daemonID, id string, project func(time.Time, json.RawMessage) (T, error)) (T, error) {
	var zero T
	if !memoryID.MatchString(id) || daemonID == "" {
		return zero, errMemoryUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, hostagent.ContainerMemoryTimeout)
	defer cancel()
	var dialed atomic.Bool
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			if !dialed.CompareAndSwap(false, true) {
				return nil, errMemoryUnavailable
			}
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
		MaxConnsPerHost: 1, MaxIdleConnsPerHost: 1,
		MaxResponseHeaderBytes: 16 << 10, DisableCompression: true,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	remaining := int64(memoryUpstreamLimit)
	read := func(path string, target any) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://engine"+path, nil)
		if err != nil {
			return errMemoryUnavailable
		}
		res, err := client.Do(req)
		if err != nil {
			return errMemoryUnavailable
		}
		defer res.Body.Close()
		if res.StatusCode == http.StatusNotFound && path != "/info" {
			return errMemoryNotFound
		}
		if res.StatusCode != http.StatusOK {
			return errMemoryUnavailable
		}
		if res.ContentLength > remaining {
			return errMemoryLimit
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, remaining+1))
		remaining -= int64(len(body))
		if remaining < 0 {
			return errMemoryLimit
		}
		if err != nil || ctx.Err() != nil || json.Unmarshal(body, target) != nil {
			return errMemoryUnavailable
		}
		return nil
	}
	var info struct{ ID string }
	if err := read("/info", &info); err != nil {
		return zero, err
	}
	if info.ID == "" {
		return zero, errMemoryUnavailable
	}
	if info.ID != daemonID {
		return zero, errMemoryBinding
	}
	var inspected struct {
		ID     string `json:"Id"`
		Config struct{ Labels map[string]string }
	}
	if err := read(fmt.Sprintf("/containers/%s/json", id), &inspected); err != nil {
		return zero, err
	}
	labels := inspected.Config.Labels
	if inspected.ID != id || labels["dill.managed"] != "true" || labels["dill.stack"] == "" || labels["dill.service"] == "" {
		return zero, errMemoryNotFound
	}
	// Docker's one-shot fast path can omit the response ID. The normal
	// non-streaming response includes the ID from the collector, which we check.
	var body json.RawMessage
	if err := read(fmt.Sprintf("/containers/%s/stats?stream=0", id), &body); err != nil {
		return zero, err
	}
	var stats struct {
		ID   string    `json:"id"`
		Read time.Time `json:"read"`
	}
	if json.Unmarshal(body, &stats) != nil || stats.ID != id || stats.Read.IsZero() {
		return zero, errMemoryUnavailable
	}
	now := time.Now()
	if ctx.Err() != nil || stats.Read.Before(now.Add(-5*time.Second)) || stats.Read.After(now.Add(time.Second)) {
		return zero, errMemoryUnavailable
	}
	result, err := project(stats.Read.UTC(), body)
	if ctx.Err() != nil || stats.Read.Before(time.Now().Add(-5*time.Second)) {
		return zero, errMemoryUnavailable
	}
	return result, err
}
