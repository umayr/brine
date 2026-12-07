package main

import (
	"context"
	"time"

	"github.com/umayr/brine/internal/engine"
)

func (*fixtureEngine) ReadContainerMetrics(_ context.Context, id string) (engine.ContainerMetrics, error) {
	cpu, n, memory := 0.0, uint64(0), uint64(123456)
	health := "healthy"
	m := engine.ContainerMetrics{ID: id, State: "running", HealthStatus: &health, RestartCount: &n,
		SampleAvailable: true, SampleAt: time.Now().UTC(), CPUPercent: &cpu, MemoryUsage: &memory, NetworkRX: &n}
	if id == containers[1].ID {
		m.SampleAt = m.SampleAt.Add(-10 * time.Minute)
	}
	return m, nil
}
