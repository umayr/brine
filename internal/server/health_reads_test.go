package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// sampledEngine lists and inspects what a test says, and counts the calls.
type sampledEngine struct {
	engine.Engine
	listed  []engine.ContainerInfo
	details map[string]engine.ContainerInfo // none: the inspect fails

	mu       sync.Mutex
	lists    int
	inspects []string
}

func (e *sampledEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	e.lists++
	return slices.Clone(e.listed), nil
}

func (e *sampledEngine) InspectContainer(_ context.Context, id string) (*engine.ContainerInfo, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.inspects = append(e.inspects, id)
	info, ok := e.details[id]
	if !ok {
		return nil, errors.New("unreadable")
	}
	return &info, nil
}

// calls is what was asked since the last time.
func (e *sampledEngine) calls() (lists int, inspects []string) {
	lists, inspects = e.lists, e.inspects
	e.lists, e.inspects = 0, nil
	slices.Sort(inspects)
	return lists, inspects
}

// put gives the engine a container: how it is listed, and what an inspect of it
// says. configured is nil for one whose inspect fails.
func (e *sampledEngine) put(id, state, since string, listed, inspected *string, configured *bool) {
	if e.details == nil {
		e.details = map[string]engine.ContainerInfo{}
	}
	e.listed = slices.DeleteFunc(e.listed, func(c engine.ContainerInfo) bool { return c.ID == id })
	e.listed = append(e.listed, engine.ContainerInfo{ID: id, Name: id, State: state, Status: since, HealthStatus: listed,
		Stack: "example", Labels: map[string]string{"dill.managed": "true", "dill.stack": "example"}})
	delete(e.details, id)
	if configured != nil {
		e.details[id] = engine.ContainerInfo{ID: id, State: state, HealthStatus: inspected, HealthConfigured: configured}
	}
}

func said(v webhooks.Observation) string {
	if v.Value != nil {
		return string(v.Availability) + " " + *v.Value
	}
	return string(v.Availability)
}

// sampled is what a sample observes of each listed container's health.
func sampled(s *Server, e *sampledEngine, target string) map[string]string {
	read := s.readHealth(context.Background(), e, target, e.listed)
	out := map[string]string{}
	for _, c := range e.listed {
		out[c.ID] = said(observedHealth(c, read[c.ID]))
	}
	return out
}

func TestSampledHealthIsWhatAnInspectOfEachContainerSays(t *testing.T) {
	t.Parallel()
	healthy, unhealthy, starting, empty := "healthy", "unhealthy", "starting", ""
	yes, no := true, false
	e := &sampledEngine{}
	const steady = "Up 2 hours"
	e.put("healthy", "running", steady, &healthy, &healthy, &yes)
	e.put("unhealthy", "running", steady, &unhealthy, &unhealthy, &yes)
	e.put("starting", "running", steady, &starting, &starting, &yes)
	e.put("unchecked", "running", steady, nil, nil, &no)
	e.put("no-status", "running", steady, nil, nil, &yes)
	e.put("empty-status", "running", steady, nil, &empty, &yes)
	e.put("unreadable", "running", steady, nil, nil, nil)
	e.put("stopped", "exited", "Exited (1) 2 hours ago", nil, &unhealthy, &yes)
	e.put("stopped-unchecked", "exited", "Exited (0) 2 hours ago", nil, nil, &no)
	e.put("paused", "paused", steady+" (Paused)", nil, &healthy, &yes)
	e.put("looping", "restarting", "Restarting (1) 3 seconds ago", nil, nil, &no)
	// Listed as running while an inspect already finds it between restarts.
	e.put("just-started", "running", "Up 3 seconds", nil, nil, &no)
	between := e.details["just-started"]
	between.State = "restarting"
	e.details["just-started"] = between

	want := map[string]string{
		"healthy": "reported healthy", "unhealthy": "reported unhealthy", "starting": "reported starting",
		"unchecked": "not_configured", "no-status": "unavailable", "empty-status": "reported ",
		"unreadable": "unavailable", "stopped": "reported unhealthy", "stopped-unchecked": "not_configured",
		"paused": "reported healthy", "looping": "not_configured", "just-started": "unavailable",
	}
	// Those the list cannot speak for are inspected every time.
	every := []string{"empty-status", "just-started", "looping", "no-status", "paused", "stopped", "unreadable"}
	first := slices.Sorted(slices.Values(append([]string{"stopped-unchecked", "unchecked"}, every...)))

	s := &Server{}
	all := inspectAll(context.Background(), e, e.listed)
	e.calls()
	for pass, asked := range [][]string{first, every, every} {
		got := sampled(s, e, "local")
		for _, c := range e.listed {
			if got[c.ID] != want[c.ID] || said(observedHealth(c, all[c.ID])) != want[c.ID] {
				t.Errorf("pass %d, %s: sampled %q, inspected %q, want %q", pass, c.ID, got[c.ID], said(observedHealth(c, all[c.ID])), want[c.ID])
			}
		}
		if _, inspects := e.calls(); !slices.Equal(inspects, asked) {
			t.Errorf("pass %d inspected %v, want %v", pass, inspects, asked)
		}
	}
}

func TestWhatAnInspectShowedOfAContainerIsForgotten(t *testing.T) {
	t.Parallel()
	healthy, unhealthy := "healthy", "unhealthy"
	yes, no := true, false
	s, _, _, _ := dispatcherServer(t)
	e := &sampledEngine{}
	step := func(name, target, id, health string, inspected bool) {
		t.Helper()
		got := sampled(s, e, target)[id]
		_, asked := e.calls()
		if got != health || slices.Contains(asked, id) != inspected {
			t.Fatalf("%s: %q, inspected %v; want %q, %v", name, got, asked, health, inspected)
		}
	}

	e.put("a", "running", "Up 2 hours", nil, nil, nil)
	step("an inspect that failed", "local", "a", "unavailable", true)
	e.put("a", "running", "Up 2 hours", nil, nil, &no)
	step("is tried again", "local", "a", "not_configured", true)
	step("and then remembered", "local", "a", "not_configured", false)
	step("for that target alone", "host:h1", "a", "not_configured", true)

	old := e.listed
	e.listed = nil
	sampled(s, e, "local")
	e.listed = old
	step("no longer listed", "local", "a", "not_configured", true)

	e.listed = nil
	e.put("b", "running", "Up 2 hours", nil, nil, &yes)
	step("a container in its place", "local", "b", "unavailable", true)

	e.put("a", "running", "Up 2 hours", nil, nil, &no)
	sampled(s, e, "local")
	s.forgetApps("local")
	step("after the target could not be read", "local", "a", "not_configured", true)

	// Podman can give a check to a container that exists.
	e.put("a", "running", "Up 2 hours", &unhealthy, &unhealthy, &yes)
	step("a health in the list", "local", "a", "reported unhealthy", false)
	step("ends what was remembered", "local", "a", "reported unhealthy", false)
	e.put("a", "running", "Up 2 hours", nil, &healthy, &yes)
	step("a list without it again", "local", "a", "reported healthy", true)

	e.put("a", "exited", "Exited (0) 2 hours ago", nil, nil, &no)
	step("unchecked", "local", "a", "not_configured", true)
	s.health.by["local"]["a"] = time.Now().Add(-uncheckedFor)
	e.put("a", "exited", "Exited (0) 2 hours ago", nil, &healthy, &yes)
	step("asked again after a while", "local", "a", "reported healthy", true)
}

// A list without some or all of its health, as when Podman's own list fails,
// leaves the engine to be asked about each container.
func TestAListWithoutHealthIsNeverTakenForHealthy(t *testing.T) {
	t.Parallel()
	healthy, unhealthy := "healthy", "unhealthy"
	yes := true
	s, e := &Server{}, &sampledEngine{}
	e.put("a", "running", "Up 2 hours", &healthy, &healthy, &yes)
	e.put("b", "running", "Up 2 hours", &healthy, &healthy, &yes)
	sampled(s, e, "local")
	e.put("a", "running", "Up 2 hours", nil, &unhealthy, &yes)
	if got := sampled(s, e, "local"); got["a"] != "reported unhealthy" || got["b"] != "reported healthy" {
		t.Fatal("partial list:", got)
	}
	e.put("a", "running", "Up 2 hours", nil, nil, nil)
	e.put("b", "running", "Up 2 hours", nil, nil, nil)
	if got := sampled(s, e, "local"); got["a"] != "unavailable" || got["b"] != "unavailable" {
		t.Fatal("no list and no inspect:", got)
	}
}

func TestSamplingFortyContainersAsksTheEngineOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	healthy, unhealthy := "healthy", "unhealthy"
	yes, no := true, false
	s, _, _, _ := dispatcherServer(t)
	e := &sampledEngine{}
	for i := range 40 {
		if id := fmt.Sprintf("c%02d", i); i%2 == 0 {
			e.put(id, "running", "Up 2 hours", &healthy, &healthy, &yes)
		} else {
			e.put(id, "running", "Up 2 hours", nil, nil, &no)
		}
	}
	s.Agent = agent.NewLocalAgent(e, s.Agent.Dill())
	ep, _, err := s.webhooks.SaveEndpoint(ctx, webhooks.Endpoint{Name: "runtime", URL: "https://hooks.example.test/runtime", Enabled: true, Events: []string{"container.health_changed"}})
	testutil.OK(t, err)
	sample := func(inspected int) {
		t.Helper()
		testutil.OK(t, s.sampleLocalRuntime(ctx))
		if lists, inspects := e.calls(); lists != 1 || len(inspects) != inspected {
			t.Fatalf("%d lists and %d inspects, want 1 and %d", lists, len(inspects), inspected)
		}
	}
	sample(20)
	sample(0)
	e.put("c00", "running", "Up 2 hours", &unhealthy, &unhealthy, &yes)
	sample(0)
	testutil.OK(t, s.webhooks.ReconcileMetadata(ctx))
	ds, err := s.webhooks.Deliveries(ctx, ep.ID)
	testutil.OK(t, err)
	if len(ds) != 1 || said(ds[0].Event.Observation.Current) != "reported unhealthy" || ds[0].Event.Container.ID != "c00" {
		t.Fatalf("deliveries: %+v", ds)
	}
}
