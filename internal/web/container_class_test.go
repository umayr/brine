package web

import (
	"testing"

	"github.com/umayr/brine/internal/engine"
)

func TestClassifyContainer(t *testing.T) {
	t.Parallel()
	unhealthy, healthy := "unhealthy", "healthy"
	for _, tc := range []struct {
		name                      string
		c                         engine.ContainerInfo
		class, group, tone, label string
	}{
		{"running", engine.ContainerInfo{State: "running", HealthStatus: &healthy}, "running", "running", "ok", "Running"},
		{"running without a health check", engine.ContainerInfo{State: "running"}, "running", "running", "ok", "Running"},
		{"unhealthy", engine.ContainerInfo{State: "running", HealthStatus: &unhealthy}, "unhealthy", "problems", "warn", "Unhealthy"},
		{"restarting", engine.ContainerInfo{State: "restarting"}, "restarting", "problems", "warn", "Restarting"},
		{"dead", engine.ContainerInfo{State: "dead"}, "failed", "problems", "err", "Dead"},
		{"exited non-zero", engine.ContainerInfo{State: "exited", Status: "Exited (1) 3 minutes ago"}, "failed", "problems", "err", "Crashed"},
		{"killed", engine.ContainerInfo{State: "exited", Status: "Exited (137) 3 minutes ago"}, "killed", "problems", "err", "Killed"},
		{"killed by a stop", engine.ContainerInfo{State: "exited", Status: "Exited (137) 3 minutes ago", Killed: engine.KilledByStop}, "stopped", "stopped", "neutral", "Stopped"},
		{"out of memory", engine.ContainerInfo{State: "exited", Status: "Exited (137) 3 minutes ago", Killed: engine.KilledByMemory}, "failed", "problems", "err", "Crashed"},
		{"told to stop", engine.ContainerInfo{State: "exited", Status: "Exited (143) 3 minutes ago"}, "stopped", "stopped", "neutral", "Stopped"},
		{"a crash is no stop", engine.ContainerInfo{State: "exited", Status: "Exited (1) 3 minutes ago", Killed: engine.KilledByStop}, "failed", "problems", "err", "Crashed"},
		{"unmanaged exited 0 is a completed job", engine.ContainerInfo{State: "exited", Status: "Exited (0) 3 minutes ago"}, "completed", "stopped", "neutral", "Stopped"},
		{"managed exited 0 is stopped", engine.ContainerInfo{State: "exited", Status: "Exited (0) 3 minutes ago", Stack: "s"}, "stopped", "stopped", "neutral", "Stopped"},
		{"exit without a code is unknown", engine.ContainerInfo{State: "exited", Status: "Exited"}, "unknown", "unknown", "unknown", "Exited, code unknown"},
		{"paused", engine.ContainerInfo{State: "paused"}, "paused", "stopped", "warn", "Paused"},
		{"created", engine.ContainerInfo{State: "created"}, "stopped", "stopped", "neutral", "Created"},
		{"unreachable", engine.ContainerInfo{State: "unreachable"}, "unknown", "unknown", "unknown", "Unknown"},
		{"unrecognised state keeps its word", engine.ContainerInfo{State: "removing"}, "unknown", "unknown", "unknown", "Removing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyContainer(tc.c)
			if got.Class != tc.class || got.Group != tc.group || got.Tone != tc.tone || got.Label != tc.label {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestContainerHealthNeverImpliesHealthy(t *testing.T) {
	t.Parallel()
	no := false
	healthy := "healthy"
	for want, c := range map[string]engine.ContainerInfo{
		"Not reported":    {},
		"No health check": {HealthConfigured: &no},
		"healthy":         {HealthStatus: &healthy},
	} {
		if got := containerHealth(c); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
