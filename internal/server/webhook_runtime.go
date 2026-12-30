package server

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

func reported(value string) webhooks.Observation {
	return webhooks.Observation{Availability: "reported", Value: &value}
}
func unavailable() webhooks.Observation { return webhooks.Observation{Availability: "unavailable"} }
func containerHealth(c *engine.ContainerInfo) webhooks.Observation {
	if c == nil {
		return unavailable()
	}
	if c.HealthStatus != nil {
		return reported(*c.HealthStatus)
	}
	if c.HealthConfigured != nil && !*c.HealthConfigured {
		return webhooks.Observation{Availability: "not_configured"}
	}
	return unavailable()
}

// observedHealth is the health observed of a listed container. what is what was
// read of it, or nil; one that names another container or state says nothing.
func observedHealth(listed engine.ContainerInfo, what *engine.ContainerInfo) webhooks.Observation {
	if what == nil || what.ID != listed.ID || what.State != listed.State {
		return unavailable()
	}
	return containerHealth(what)
}

// Aggregate only fully observed membership. Unchecked containers do not prove
// health. Non-running, missing or unrecognized health values remain unavailable.
func aggregateHealth(containers []engine.ContainerInfo, health []webhooks.Observation) webhooks.Observation {
	if len(containers) == 0 {
		return webhooks.Observation{Availability: "empty"}
	}
	unchecked := 0
	starting, unhealthy := false, false
	for i, c := range containers {
		if c.State != "running" || i >= len(health) {
			return unavailable()
		}
		v := health[i]
		if v.Availability == "not_configured" {
			unchecked++
			continue
		}
		if v.Availability != "reported" || v.Value == nil {
			return unavailable()
		}
		switch *v.Value {
		case "unhealthy":
			unhealthy = true
		case "starting":
			starting = true
		case "healthy":
		default:
			return unavailable()
		}
	}
	if unchecked == len(containers) {
		return webhooks.Observation{Availability: "not_configured"}
	}
	if unchecked > 0 {
		return unavailable()
	}
	if unhealthy {
		return reported("unhealthy")
	}
	if starting {
		return reported("starting")
	}
	return reported("healthy")
}
func observationKey(e webhooks.Event) string {
	container := ""
	if e.Container != nil {
		container = e.Container.ID
	}
	sum := sha256.Sum256([]byte(e.Type + "\x00" + e.Target.ID + "\x00" + e.Stack.ID + "\x00" + container))
	return fmt.Sprintf("%x", sum)
}

// runtimeSample is one read of a target's containers, this machine's or a
// paired host's.
type runtimeSample struct {
	target    webhooks.Resource
	listed    []engine.ContainerInfo
	listErr   error
	inspected map[string]*engine.ContainerInfo // by ID; see readHealth
	// deploys says whether the stack's containers on this target are its own.
	deploys func(*store.Stack) bool
}

func (s *Server) sampleLocalRuntime(ctx context.Context) error {
	readCtx, cancel := context.WithTimeout(ctx, inspectTimeout)
	defer cancel()
	// The reading is kept: alerts judge this machine by it, and read it no more.
	listed, e := s.web.KeepLocalContainers(func() ([]engine.ContainerInfo, error) { return s.Agent.Engine().ListContainers(readCtx) })
	target := webhooks.Resource{ID: (&webhookDispatcher{s: s}).localTargetID(), Name: "Local", Kind: s.Agent.Dill().Engine}
	var inspected map[string]*engine.ContainerInfo
	if e == nil {
		inspected = s.readHealth(readCtx, s.Agent.Engine(), target.ID, listed)
	}
	return s.observeRuntime(ctx, runtimeSample{
		target: target, listed: listed, listErr: e, inspected: inspected,
		// A stack that deploys to a paired host does not own this machine's
		// containers, whatever their name says.
		deploys: func(st *store.Stack) bool { return st.Host == "" },
	})
}

// inspectTimeout bounds one round of health reads of a target's containers,
// inspectsAtOnce how many the engine is asked for at a time.
const (
	inspectTimeout = 20 * time.Second
	inspectsAtOnce = 8
)

// inspectAll reads each of the listed containers, unless there are too many to
// observe. One that could not be read is not in the answer.
func inspectAll(ctx context.Context, eng engine.Engine, listed []engine.ContainerInfo) map[string]*engine.ContainerInfo {
	out := map[string]*engine.ContainerInfo{}
	if len(listed) > webhooks.MaxObserved {
		return out
	}
	var mu sync.Mutex
	var reads sync.WaitGroup
	slots := make(chan struct{}, inspectsAtOnce)
	for _, c := range listed {
		slots <- struct{}{}
		reads.Go(func() {
			defer func() { <-slots }()
			if info, err := eng.InspectContainer(ctx, c.ID); err == nil && info != nil {
				mu.Lock()
				defer mu.Unlock()
				out[c.ID] = info
			}
		})
	}
	reads.Wait()
	return out
}

// observeHost turns the background read of a paired host into the same
// observations as this machine's sample. A host that cannot be read is one
// connectivity change: what was last seen of its containers and stacks is kept,
// not replaced, so that coming back reports only what differs and a host that
// is offline is never said to have stopped anything.
func (s *Server) observeHost(ctx context.Context, read fleet.HostRead) {
	// A host that connects may have jobs a deploy stopped.
	if paired, connected := read.Current(); paired && ctx.Err() == nil {
		s.deploys.HostSeen(read.Host.ID, connected && read.Err == nil)
	}
	if s.webhooks == nil {
		return
	}
	// Health is read before anything is recorded, so a connection lost half way
	// is one offline host and not a host of containers with unknown health.
	var inspected map[string]*engine.ContainerInfo
	if read.Err == nil {
		readCtx, cancel := context.WithTimeout(ctx, inspectTimeout)
		inspected = s.readHealth(readCtx, read.Engine, hostTargetID(read.Host.ID), read.Containers)
		cancel()
	}
	paired, connected := read.Current()
	if ctx.Err() != nil || !paired {
		return
	}
	target := webhooks.Resource{ID: hostTargetID(read.Host.ID), Name: read.Host.Name, Kind: "host"}
	if read.Err != nil || !connected {
		// Unknown is neither broken nor fixed.
		s.forgetApps(target.ID)
		event := webhooks.Event{Type: "target.connectivity_changed", Target: target}
		if err := s.webhooks.Observe(ctx, target.ID, []webhooks.Reading{{Key: observationKey(event), Event: event, Observation: unavailable()}}, false); err != nil {
			log.Printf("webhooks: host %s was not observed: %v", read.Host.ID, err)
		}
		return
	}
	err := s.observeRuntime(ctx, runtimeSample{
		target: target, listed: read.Containers, inspected: inspected,
		deploys: func(st *store.Stack) bool { return st.Host == read.Host.ID },
	})
	if err != nil && ctx.Err() == nil {
		log.Printf("webhooks: host %s was not observed: %v", read.Host.ID, err)
	}
}

// forgetApps starts the times of a target's apps again: it could not be read.
// What was remembered of its containers goes too.
func (s *Server) forgetApps(targetID string) {
	s.health.keep(targetID, nil)
	s.webhooks.ForgetApps(targetID)
	if s.keeper != nil {
		s.keeper.forget(targetID)
	}
}

func (s *Server) observeRuntime(ctx context.Context, sample runtimeSample) error {
	target := sample.target
	var readings []webhooks.Reading
	read := func(e webhooks.Event, v webhooks.Observation) {
		e.Target = target
		readings = append(readings, webhooks.Reading{Key: observationKey(e), Event: e, Observation: v})
	}
	// failed records that nothing is known of the target's containers.
	failed := func(connection webhooks.Observation, why error) error {
		s.forgetApps(target.ID)
		readings = nil
		read(webhooks.Event{Type: "target.connectivity_changed"}, connection)
		if err := s.webhooks.Observe(ctx, target.ID, readings, true); err != nil {
			return err
		}
		return why
	}
	listed := sample.listed
	if sample.listErr != nil {
		return failed(unavailable(), webhooks.ErrInvalid)
	}
	if len(listed) > webhooks.MaxObserved {
		return failed(reported("available"), webhooks.ErrCapacity)
	}
	stacks, e := s.Stacks.List()
	if e != nil {
		return failed(reported("available"), webhooks.ErrInvalid)
	}
	read(webhooks.Event{Type: "target.connectivity_changed"}, reported("available"))
	byName := map[string]*store.Stack{}
	for _, st := range stacks {
		if sample.deploys(st) {
			byName[st.Name] = st
		}
	}
	grouped := map[string][]engine.ContainerInfo{}
	healths := map[string][]webhooks.Observation{}
	for _, c := range listed {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		base := webhooks.Event{Container: &webhooks.Resource{ID: c.ID, Name: c.Name, Kind: "container"}}
		st := byName[c.Stack]
		if c.Labels["dill.managed"] != "true" || c.Stack == "" || c.Labels["dill.stack"] != c.Stack {
			st = nil
		}
		if st != nil {
			base.Stack = webhooks.Resource{ID: webhookStackID(st), Name: st.Name, Kind: "stack"}
			kind := "workspace"
			if st.Git != nil {
				kind = "git"
			}
			base.Source = webhooks.Resource{Kind: kind}
		}
		base.Type = "container.state_changed"
		read(base, reported(c.State))
		h := observedHealth(c, sample.inspected[c.ID])
		base.Type = "container.health_changed"
		read(base, h)
		if st != nil {
			grouped[st.Name] = append(grouped[st.Name], c)
			healths[st.Name] = append(healths[st.Name], h)
		}
	}
	for name, st := range byName {
		// A workspace alone does not attest an execution target. Missing prior
		// membership is unavailable below, never invented as empty.
		if len(grouped[name]) == 0 {
			continue
		}
		read(webhooks.Event{Type: "stack.health_changed", Stack: webhooks.Resource{ID: webhookStackID(st), Name: name, Kind: "stack"}}, aggregateHealth(grouped[name], healths[name]))
	}
	if err := s.webhooks.Observe(ctx, target.ID, readings, true); err != nil {
		return err
	}
	if s.keeper != nil {
		s.keeper.sample(target.ID, s.keptSamples(target, byName, grouped, healths))
	}
	return s.webhooks.WatchApps(ctx, target, s.appSamples(target.ID, byName, grouped, healths))
}
