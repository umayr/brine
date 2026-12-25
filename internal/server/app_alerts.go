package server

import (
	"slices"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
	"github.com/umayr/brine/internal/webhooks"
)

// appSamples is what one sample says of each stack of a target. It reads
// nothing from the engine: the list and the health are the sample's.
func (s *Server) appSamples(targetID string, stacks map[string]*store.Stack, containers map[string][]engine.ContainerInfo, health map[string][]webhooks.Observation) []webhooks.AppSample {
	samples := make([]webhooks.AppSample, 0, len(stacks))
	for name, st := range stacks {
		sample := webhooks.AppSample{Stack: webhooks.Resource{ID: webhookStackID(st), Name: name, Kind: "stack"}}
		var stopped *bool
		var waits []string // told as an app that waits, not as a broken one
		if s.keeper != nil {
			waits, _ = s.keeper.waiting(targetID, sample.Stack.ID)
		}
		for i, c := range containers[name] {
			h := health[name][i]
			if c.State == "running" && c.HealthStatus == nil {
				c.HealthStatus = h.Value
			}
			service, broken, unknown, running, ok := web.AppContainer(c, name, false)
			if !ok {
				continue
			}
			// Only a broken one can turn out to have been stopped, so the
			// records are read for no other.
			if broken && s.web != nil {
				if stopped == nil {
					v := s.web.StoppedByBrine(st)
					stopped = &v
				}
				_, broken, _, _, _ = web.AppContainer(c, name, *stopped)
			}
			switch {
			case slices.Contains(waits, service):
				sample.Unknown = true
			case broken:
				sample.Broken = append(sample.Broken, service)
			case unknown || c.State == "running" && h.Availability == "unavailable":
				sample.Unknown = true
			case running:
				sample.Running = append(sample.Running, service)
			}
		}
		if s.deploys != nil {
			sample.Held = func() bool {
				return s.deploys.Requests.Occupied(st.Name, st.CreatedAt) || s.deploys.Requests.Moving != nil && s.deploys.Requests.Moving(st.Name) != nil
			}
		}
		samples = append(samples, sample)
	}
	return samples
}
