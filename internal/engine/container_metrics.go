package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"time"
)

// ContainerMetricsReader is an optional read-only engine capability.
type ContainerMetricsReader interface {
	ReadContainerMetrics(context.Context, string) (ContainerMetrics, error)
}

type ContainerMetrics struct {
	ID               string    `json:"id"`
	State            string    `json:"state"`
	HealthStatus     *string   `json:"health_status,omitempty"`
	HealthConfigured *bool     `json:"health_configured,omitempty"`
	RestartCount     *uint64   `json:"restart_count,omitempty"`
	SampleAt         time.Time `json:"sample_at"`
	SampleAvailable  bool      `json:"sample_available"`
	CPUPercent       *float64  `json:"cpu_percent,omitempty"`
	MemoryUsage      *uint64   `json:"memory_usage,omitempty"`
	MemoryLimit      *uint64   `json:"memory_limit,omitempty"`
	NetworkRX        *uint64   `json:"network_rx,omitempty"`
	NetworkTX        *uint64   `json:"network_tx,omitempty"`
}

var errMetricsUnavailable = errors.New("container metrics unavailable")

func (g *LifecycleGuard) ReadContainerMetrics(ctx context.Context, id string) (ContainerMetrics, error) {
	if g == nil {
		return ContainerMetrics{}, errMetricsUnavailable
	}
	r, ok := g.Engine.(ContainerMetricsReader)
	if !ok {
		return ContainerMetrics{}, errMetricsUnavailable
	}
	return r.ReadContainerMetrics(ctx, id)
}

type metricCPU struct {
	Usage struct {
		Total  *uint64   `json:"total_usage"`
		PerCPU *[]uint64 `json:"percpu_usage"`
	} `json:"cpu_usage"`
	System *uint64 `json:"system_cpu_usage"`
	Online *uint64 `json:"online_cpus"`
}
type metricStats struct {
	Read     time.Time `json:"read"`
	CPU      metricCPU `json:"cpu_stats"`
	Previous metricCPU `json:"precpu_stats"`
	Memory   struct {
		Usage *uint64 `json:"usage"`
		Limit *uint64 `json:"limit"`
	} `json:"memory_stats"`
	Networks map[string]struct {
		RX *uint64 `json:"rx_bytes"`
		TX *uint64 `json:"tx_bytes"`
	} `json:"networks"`
}

// cpuWindow is the time between two readings of an engine that compares none.
// Tests shorten it.
var cpuWindow = time.Second

// cpuBetween is the CPU a container used between two readings, 100 for one core.
func cpuBetween(first, later *metricStats) *float64 {
	passed := later.Read.Sub(first.Read)
	if first.CPU.Usage.Total == nil || later.CPU.Usage.Total == nil || *later.CPU.Usage.Total < *first.CPU.Usage.Total || passed <= 0 {
		return nil
	}
	value := float64(*later.CPU.Usage.Total-*first.CPU.Usage.Total) / float64(passed) * 100
	return &value
}

// readStats is one reading, or nil.
func (e *DockerEngine) readStats(ctx context.Context, id string) *metricStats {
	response, err := e.cli.ContainerStats(ctx, id, false)
	if err != nil {
		return nil
	}
	defer response.Body.Close()
	const max = 256 * 1024
	data, err := io.ReadAll(io.LimitReader(response.Body, max+1))
	if err != nil || len(data) > max {
		return nil
	}
	var s *metricStats
	if json.Unmarshal(data, &s) != nil {
		return nil
	}
	return s
}

func (e *DockerEngine) ReadContainerMetrics(ctx context.Context, id string) (ContainerMetrics, error) {
	if e == nil || !IsSharedRead(ctx) {
		return e.readContainerMetrics(ctx, id)
	}
	return Share(&e.reads, ctx, "metrics/"+id, func(ctx context.Context) (ContainerMetrics, error) {
		return e.readContainerMetrics(ctx, id)
	})
}

func (e *DockerEngine) readContainerMetrics(ctx context.Context, id string) (ContainerMetrics, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if e == nil || e.cli == nil || id == "" {
		return ContainerMetrics{}, errMetricsUnavailable
	}
	inspected, raw, err := e.cli.ContainerInspectWithRaw(ctx, id, false)
	if err != nil || inspected.ContainerJSONBase == nil || inspected.ID != id || inspected.State == nil || inspected.Config == nil {
		return ContainerMetrics{}, errMetricsUnavailable
	}
	m := ContainerMetrics{ID: inspected.ID, State: inspected.State.Status}
	configured := inspected.Config.Healthcheck != nil && len(inspected.Config.Healthcheck.Test) > 0 && inspected.Config.Healthcheck.Test[0] != "NONE"
	m.HealthConfigured = &configured
	if inspected.State.Health != nil && inspected.State.Health.Status != "" {
		status := inspected.State.Health.Status
		m.HealthStatus = &status
	}
	var restart struct {
		Count *uint64 `json:"RestartCount"`
	}
	if json.Unmarshal(raw, &restart) == nil {
		m.RestartCount = restart.Count
	}
	if !inspected.State.Running || inspected.State.Paused || inspected.State.Restarting || inspected.State.Status != "running" {
		return m, nil
	}
	s := e.readStats(ctx, id)
	if s == nil {
		return m, nil
	}
	if s.Previous.System == nil && s.CPU.Usage.Total != nil && !s.Read.IsZero() {
		// Podman: one reading has no earlier one to compare with, and its system
		// total leaves out idle time, so the share is of the time that passed.
		select {
		case <-time.After(cpuWindow):
		case <-ctx.Done():
		}
		if later := e.readStats(ctx, id); later != nil {
			m.CPUPercent = cpuBetween(s, later)
			s = later
		}
	}
	m.SampleAt = s.Read
	m.MemoryUsage, m.MemoryLimit = s.Memory.Usage, s.Memory.Limit
	count := uint64(0)
	if s.CPU.Online != nil && *s.CPU.Online > 0 {
		count = *s.CPU.Online
	} else if s.CPU.Usage.PerCPU != nil {
		count = uint64(len(*s.CPU.Usage.PerCPU))
	}
	a, b, c, d := s.CPU.Usage.Total, s.Previous.Usage.Total, s.CPU.System, s.Previous.System
	if count > 0 && a != nil && b != nil && c != nil && d != nil && *a >= *b && *c > *d {
		value := float64(*a-*b) / float64(*c-*d) * float64(count) * 100
		m.CPUPercent = &value
	}
	if len(s.Networks) > 0 {
		var rx, tx uint64
		rxOK, txOK := true, true
		for _, n := range s.Networks {
			if n.RX == nil || (n.RX != nil && math.MaxUint64-rx < *n.RX) {
				rxOK = false
			} else {
				rx += *n.RX
			}
			if n.TX == nil || (n.TX != nil && math.MaxUint64-tx < *n.TX) {
				txOK = false
			} else {
				tx += *n.TX
			}
		}
		if rxOK {
			m.NetworkRX = &rx
		}
		if txOK {
			m.NetworkTX = &tx
		}
	}
	m.SampleAvailable = !m.SampleAt.IsZero() || m.CPUPercent != nil || m.MemoryUsage != nil || m.MemoryLimit != nil || m.NetworkRX != nil || m.NetworkTX != nil
	return m, nil
}
