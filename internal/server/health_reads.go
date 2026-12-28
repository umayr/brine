package server

import (
	"context"
	"sync"
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/webhooks"
)

// uncheckedFor is how long a container is taken to still have no health check.
// Podman can add one to a container that exists.
const uncheckedFor = 5 * time.Minute

// healthMemory holds, by target and container ID, when an inspect showed a
// container to have no health check. Nothing else of an inspect is kept.
type healthMemory struct {
	mu sync.Mutex
	by map[string]map[string]time.Time
}

func (m *healthMemory) of(targetID string) map[string]time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.by[targetID] // replaced whole by keep, never written to
}

func (m *healthMemory) keep(targetID string, unchecked map[string]time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.by == nil {
		m.by = map[string]map[string]time.Time{}
	}
	m.by[targetID] = unchecked
}

// readHealth is what a sample knows of each listed container's health, by ID:
// its list entry where that says it all, and otherwise an inspect. The list
// says it all for a settled container that runs with a health reported, or
// that was lately shown to have no health check. A container that could be
// read neither way is not in the answer.
func (s *Server) readHealth(ctx context.Context, eng engine.Engine, targetID string, listed []engine.ContainerInfo) map[string]*engine.ContainerInfo {
	out := map[string]*engine.ContainerInfo{}
	if len(listed) > webhooks.MaxObserved {
		return out
	}
	known, unchecked := s.health.of(targetID), map[string]time.Time{}
	var ask []engine.ContainerInfo
	for _, c := range listed {
		at, ok := known[c.ID]
		switch {
		case engine.Unsettled(c):
			ask = append(ask, c)
		case c.State == "running" && c.HealthStatus != nil:
			out[c.ID] = &c
		case c.HealthStatus == nil && ok && time.Since(at) < uncheckedFor:
			unchecked[c.ID] = at
			c.HealthConfigured = new(false)
			out[c.ID] = &c
		default:
			ask = append(ask, c)
		}
	}
	for id, info := range inspectAll(ctx, eng, ask) {
		out[id] = info
		if info.ID == id && info.HealthStatus == nil && info.HealthConfigured != nil && !*info.HealthConfigured {
			unchecked[id] = time.Now()
		}
	}
	// What is no longer listed is forgotten.
	s.health.keep(targetID, unchecked)
	return out
}
