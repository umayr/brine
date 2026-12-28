package server

import (
	"slices"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// appSamples is what one sample says of each stack of a target. It reads
// nothing from the engine: the list and the health are the sample's.
func (s *Server) appSamples(targetID string, stacks map[string]*store.Stack, containers map[string][]engine.ContainerInfo, health map[string][]webhooks.Observation) []webhooks.AppSample {
	samples := make([]webhooks.AppSample, 0, len(stacks))
	for name, st := range stacks {
		sample := webhooks.AppSample{Stack: webhooks.Resource{ID: webhookStackID(st), Name: name, Kind: "stack"}, Broken: map[string]string{}}
		var waits []string // told as an app that waits, not as a broken one
		if s.keeper != nil {
			waits, _ = s.keeper.waiting(targetID, sample.Stack.ID)
		}
		for i, c := range s.deploys.Marked(st, containers[name]) {
			h := health[name][i]
			if c.State == "running" && c.HealthStatus == nil {
				c.HealthStatus = h.Value
			}
			service, broken, unknown, running, ok := deploys.AppContainer(c, name)
			if !ok {
				continue
			}
			switch {
			case slices.Contains(waits, service):
				sample.Unknown = true
			case broken != "":
				if was := sample.Broken[service]; was == "" || deploys.WorseWord(broken, was) {
					sample.Broken[service] = broken
				}
			case unknown || c.State == "running" && h.Availability == "unavailable":
				sample.Unknown = true
			case running:
				sample.Running = append(sample.Running, service)
			}
		}
		sample.Held = func() bool {
			return s.deploys.Requests.Occupied(st.ID, st.CreatedAt) || s.deploys.Requests.Moving(st.ID) != nil
		}
		samples = append(samples, sample)
	}
	return samples
}
