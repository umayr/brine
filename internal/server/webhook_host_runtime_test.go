package server

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
	"github.com/umayr/brine/internal/webhooks"
)

type watchRig struct {
	t      *testing.T
	s      *Server
	st     *store.FSStore
	lab    *hosttest.Lab
	engine *hosttest.Engine
	agent  *hosttest.Agent
	id     string
	watch  *web.HostWatcher
	ep     webhooks.Endpoint
	seen   map[string]bool
}

func checked(name, stack, health string) engine.ContainerInfo {
	yes := true
	c := engine.ContainerInfo{Name: name, Image: "x", State: "running", HealthStatus: &health, HealthConfigured: &yes, Labels: map[string]string{}}
	if stack != "" {
		c.Labels["dill.managed"], c.Labels["dill.stack"] = "true", stack
	}
	return c
}

// newWatchRig is a paired host that deploys the stack "example", with one of
// its containers, one that claims a stack Brine does not know and one of none.
func newWatchRig(t *testing.T) *watchRig {
	t.Helper()
	s, st, _, _ := dispatcherServer(t)
	lab, err := hosttest.NewLab(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lab.Close)
	s.EnableHosts(lab.Manager(), lab.Manager())
	r := &watchRig{t: t, s: s, st: st, lab: lab, seen: map[string]bool{},
		engine: hosttest.NewEngine("e", checked("web", "example", "healthy"), checked("stray", "unknown-stack", "healthy"), checked("loose", "", "healthy"))}
	r.agent, err = lab.Pair("media", agentapi.Access_ACCESS_DEPLOY, &hosttest.Service{Engine: r.engine, Description: &agentapi.DescribeResponse{Engine: &agentapi.EngineInfo{Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER, Id: "eng"}}})
	if err != nil {
		t.Fatal(err)
	}
	r.id = lab.Manager().List()[0].ID
	if err := st.SetHost("example", r.id); err != nil {
		t.Fatal(err)
	}
	r.ep, _, err = s.webhooks.SaveEndpoint(context.Background(), webhooks.Endpoint{Name: "runtime", URL: "https://hooks.example.test/runtime", Enabled: true, Events: []string{"container.state_changed", "container.health_changed", "stack.health_changed", "target.connectivity_changed"}})
	if err != nil {
		t.Fatal(err)
	}
	r.watch = s.web.HostWatcher(s.observeHost)
	return r
}

// pass reads every host once and returns the events that are new since the
// last pass, as "type subject value", sorted.
func (r *watchRig) pass() []string {
	r.t.Helper()
	ctx := context.Background()
	r.watch.Pass(ctx)
	r.watch.Wait()
	if err := r.s.webhooks.ReconcileMetadata(ctx); err != nil {
		r.t.Fatal(err)
	}
	deliveries, err := r.s.webhooks.Deliveries(ctx, r.ep.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	out := []string{}
	for _, d := range deliveries {
		e := d.Event
		if r.seen[e.ID] {
			continue
		}
		r.seen[e.ID] = true
		if e.Target.ID != hostTargetID(r.id) || e.Target.Kind != "host" || e.Target.Name != "media" {
			r.t.Fatalf("target: %+v", e.Target)
		}
		subject := e.Stack.Name
		if e.Container != nil {
			subject = e.Container.Name + "/" + e.Stack.Name
		}
		value := string(e.Observation.Current.Availability)
		if e.Observation.Current.Value != nil {
			value = *e.Observation.Current.Value
		}
		out = append(out, e.Type+" "+subject+" "+value)
	}
	sort.Strings(out)
	return out
}

func (r *watchRig) want(step string, events ...string) {
	r.t.Helper()
	if got := r.pass(); strings.Join(got, "\n") != strings.Join(events, "\n") {
		r.t.Fatalf("%s: got %q, want %q", step, got, events)
	}
}

func TestPairedHostHealthChangeSendsOneEvent(t *testing.T) {
	r := newWatchRig(t)
	r.want("first sight")
	r.want("nothing changed")
	r.engine.Set(checked("web", "example", "unhealthy"))
	r.want("health change", "container.health_changed web/example unhealthy", "stack.health_changed example unhealthy")
	r.want("reported once")
	// Containers of no stack Brine deploys here say nothing of a stack.
	r.engine.Set(checked("stray", "unknown-stack", "unhealthy"))
	r.want("unknown stack", "container.health_changed stray/ unhealthy")
	// A restart of Brine keeps what was seen: nothing is sent again.
	r.watch = r.s.web.HostWatcher(r.s.observeHost)
	r.want("after a restart")
}

func TestPairedHostStackRules(t *testing.T) {
	r := newWatchRig(t)
	// A stack that is not deployed to this host does not own its containers.
	if err := r.st.SetHost("example", "0000000000000000"); err != nil {
		t.Fatal(err)
	}
	r.want("first sight")
	r.engine.Set(checked("web", "example", "unhealthy"))
	r.want("another host's stack", "container.health_changed web/ unhealthy")
}

func TestPairedHostDisconnectAndReconnect(t *testing.T) {
	r := newWatchRig(t)
	r.want("first sight")
	r.agent.Stop()
	r.want("offline", "target.connectivity_changed  unavailable")
	r.want("still offline")
	if err := r.agent.Reconnect(r.lab.Manager(), "media"); err != nil {
		t.Fatal(err)
	}
	r.want("back, unchanged", "target.connectivity_changed  available")
	// What changed while it was away is reported once it is back.
	r.agent.Stop()
	r.want("offline again", "target.connectivity_changed  unavailable")
	exited := checked("web", "example", "healthy")
	exited.State = "exited"
	r.engine.Set(exited)
	if err := r.agent.Reconnect(r.lab.Manager(), "media"); err != nil {
		t.Fatal(err)
	}
	r.want("back, changed", "container.state_changed web/example exited", "stack.health_changed example unavailable", "target.connectivity_changed  available")
	// An engine that stops answering is the host not being readable too.
	r.engine.SetDown(true)
	r.want("engine down", "target.connectivity_changed  unavailable")
}

func TestRevokedHostIsNotReadOrReported(t *testing.T) {
	r := newWatchRig(t)
	r.want("first sight")
	lists := r.engine.Lists()
	if err := r.lab.Manager().Revoke(context.Background(), r.id); err != nil {
		t.Fatal(err)
	}
	r.engine.Set(checked("web", "example", "unhealthy"))
	r.want("revoked")
	if r.engine.Lists() != lists {
		t.Fatal("a revoked host was read")
	}
}

// Run starts the background reader where paired hosts are enabled, and returns
// with it stopped.
func TestRunReadsPairedHostsAndStops(t *testing.T) {
	r := newWatchRig(t)
	r.s.cfg.Bind, r.s.cfg.Port = "127.0.0.1", "0"
	// Run opens the webhook store itself.
	if err := r.s.webhooks.Close(); err != nil {
		t.Fatal(err)
	}
	r.s.webhooks = nil
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.s.Run(ctx) }()
	for deadline := time.Now().Add(10 * time.Second); r.engine.Lists() == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Error("no paired host was read")
			break
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not stop")
	}
}
