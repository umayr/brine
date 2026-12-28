package server

import (
	"fmt"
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
	if !reflect.DeepEqual(got.Broken, map[string]string{"loop": "restarting", "sick": "unhealthy", "dead": "crashed", "killed": "killed"}) || !reflect.DeepEqual(got.Running, []string{"web"}) || got.Unknown {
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

// A service with containers that differ is said by the worst of their words, in
// whichever order they are read.
func TestAppSamplesSayTheWorstWordOfAService(t *testing.T) {
	t.Parallel()
	s := newServer(t, Deps{})
	stacks := map[string]*store.Stack{"media": {ID: "media", Name: "media"}}
	unhealthy := "unhealthy"
	of := map[string]engine.ContainerInfo{
		"crashed":    {State: "exited", Status: "Exited (1) 1 minute ago"},
		"killed":     {State: "exited", Status: "Exited (137) 1 minute ago"},
		"restarting": {State: "restarting"},
		"unhealthy":  {State: "running", HealthStatus: &unhealthy},
		"no network": {State: "running", CutOff: engine.CutOffDue},
		"running":    {State: "running"},
	}
	for _, test := range []struct{ worse, other string }{
		{"crashed", "killed"}, {"killed", "restarting"}, {"restarting", "unhealthy"}, {"unhealthy", "no network"}, {"no network", "running"},
	} {
		for _, words := range [][]string{{test.worse, test.other}, {test.other, test.worse}} {
			var containers []engine.ContainerInfo
			for i, word := range words {
				c := of[word]
				c.Name, c.Labels = fmt.Sprintf("media-web-%d", i+1), map[string]string{"dill.service": "web"}
				containers = append(containers, c)
			}
			health := []webhooks.Observation{{Availability: "not_configured"}, {Availability: "not_configured"}}
			got := s.appSamples("local", stacks, map[string][]engine.ContainerInfo{"media": containers}, map[string][]webhooks.Observation{"media": health})
			if want := map[string]string{"web": test.worse}; len(got) != 1 || !reflect.DeepEqual(got[0].Broken, want) {
				t.Errorf("%v: %+v", words, got)
			}
		}
	}
}
