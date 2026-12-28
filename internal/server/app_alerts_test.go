package server

import (
	"reflect"
	"testing"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

func TestAppSamplesUseTheRuleOfNeedsAttention(t *testing.T) {
	t.Parallel()
	s := newServer(t, Deps{})
	stacks := map[string]*store.Stack{"media": {ID: "media", Name: "media"}}
	container := func(service, state, status, health string) engine.ContainerInfo {
		c := engine.ContainerInfo{Name: service, State: state, Status: status, Labels: map[string]string{"dill.service": service}}
		if health != "" {
			c.HealthStatus = &health
		}
		return c
	}
	job := container("migrate", "exited", "Exited (1) 1 minute ago", "")
	job.Labels["dill.job-name"] = "migrate"
	containers := []engine.ContainerInfo{
		container("web", "running", "Up 2 hours", "healthy"),
		container("loop", "restarting", "Restarting (1) 3 seconds ago", ""),
		container("sick", "running", "Up 2 hours (unhealthy)", "unhealthy"),
		container("dead", "exited", "Exited (1) 1 minute ago", ""),
		container("once", "exited", "Exited (0) 1 minute ago", ""),
		container("asked", "exited", "Exited (143) 1 minute ago", ""),
		container("killed", "exited", "Exited (137) 1 minute ago", ""),
		container("ended", "exited", "Exited (137) 1 minute ago", ""),
		job,
	}
	containers[7].Killed = engine.KilledByStop
	health := make([]webhooks.Observation, len(containers))
	for i := range health {
		health[i] = webhooks.Observation{Availability: "not_configured"}
	}
	sample := func() webhooks.AppSample {
		t.Helper()
		out := s.appSamples("local", stacks, map[string][]engine.ContainerInfo{"media": containers}, map[string][]webhooks.Observation{"media": health})
		if len(out) != 1 {
			t.Fatal(out)
		}
		return out[0]
	}
	got := sample()
	if !reflect.DeepEqual(got.Broken, []string{"loop", "sick", "dead", "killed"}) || !reflect.DeepEqual(got.Running, []string{"web"}) || got.Unknown {
		t.Fatalf("%+v", got)
	}
	// A running container whose health cannot be read, or has not answered,
	// is neither broken nor fine.
	for _, h := range []webhooks.Observation{unavailable(), reported("starting")} {
		containers[0] = container("web", "running", "Up 2 hours", "")
		health[0] = h
		if got := sample(); !got.Unknown || len(got.Running) != 0 {
			t.Fatalf("%v: %+v", h, got)
		}
	}
}
