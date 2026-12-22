package server

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log"
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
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
	target  webhooks.Resource
	listed  []engine.ContainerInfo
	listErr error
	inspect func(id string) (*engine.ContainerInfo, error)
	// deploys says whether the stack's containers on this target are its own.
	deploys func(*store.Stack) bool
}

func (s *Server) sampleLocalRuntime(ctx context.Context) error {
	if s.agent == nil || s.agent.Engine() == nil || s.agent.Dill() == nil {
		return webhooks.ErrInvalid
	}
	readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	listed, e := s.agent.Engine().ListContainers(readCtx)
	return s.observeRuntime(ctx, runtimeSample{
		target: webhooks.Resource{ID: (&webhookDispatcher{s: s}).localTargetID(), Name: "Local", Kind: s.agent.Dill().Engine},
		listed: listed, listErr: e,
		inspect: func(id string) (*engine.ContainerInfo, error) { return s.agent.Engine().InspectContainer(readCtx, id) },
		// A stack that deploys to a paired host does not own this machine's
		// containers, whatever their name says.
		deploys: func(st *store.Stack) bool { return st.Host == "" },
	})
}

// hostInspectTimeout bounds the health reads of one host's containers.
const hostInspectTimeout = 20 * time.Second

// observeHost turns the background read of a paired host into the same
// observations as this machine's sample. A host that cannot be read is one
// connectivity change: what was last seen of its containers and stacks is kept,
// not replaced, so that coming back reports only what differs and a host that
// is offline is never said to have stopped anything.
func (s *Server) observeHost(ctx context.Context, read web.HostRead) {
	if s.webhooks == nil {
		return
	}
	// Health is read before anything is recorded, so a connection lost half way
	// is one offline host and not a host of containers with unknown health.
	type answer struct {
		info *engine.ContainerInfo
		err  error
	}
	inspected := map[string]answer{}
	if read.Err == nil && len(read.Containers) <= maxSampledContainers {
		readCtx, cancel := context.WithTimeout(ctx, hostInspectTimeout)
		defer cancel()
		for _, c := range read.Containers {
			info, err := read.Engine.InspectContainer(readCtx, c.ID)
			inspected[c.ID] = answer{info, err}
		}
	}
	paired, connected := read.Current()
	if ctx.Err() != nil || !paired {
		return
	}
	target := webhooks.Resource{ID: hostTargetID(read.Host.ID), Name: read.Host.Name, Kind: "host"}
	if read.Err != nil || !connected {
		event := webhooks.Event{Type: "target.connectivity_changed", Target: target}
		if err := s.webhooks.Observe(ctx, observationKey(event), event, unavailable()); err != nil {
			log.Printf("webhooks: host %s was not observed: %v", read.Host.ID, err)
		}
		return
	}
	err := s.observeRuntime(ctx, runtimeSample{
		target: target, listed: read.Containers,
		inspect: func(id string) (*engine.ContainerInfo, error) { return inspected[id].info, inspected[id].err },
		deploys: func(st *store.Stack) bool { return st.Host == read.Host.ID },
	})
	if err != nil && ctx.Err() == nil {
		log.Printf("webhooks: host %s was not observed: %v", read.Host.ID, err)
	}
}

// maxSampledContainers is the most containers of one target that are observed.
const maxSampledContainers = 256

func (s *Server) observeRuntime(ctx context.Context, sample runtimeSample) error {
	target := sample.target
	seen := map[string]bool{}
	observe := func(e webhooks.Event, v webhooks.Observation) error {
		e.Target = target
		key := observationKey(e)
		seen[key] = true
		return s.webhooks.Observe(ctx, key, e, v)
	}
	listed, e := sample.listed, sample.listErr
	connection := reported("available")
	if e != nil {
		connection = unavailable()
	}
	if err := observe(webhooks.Event{Type: "target.connectivity_changed"}, connection); err != nil {
		return err
	}
	if e != nil {
		if err := s.webhooks.MarkUnobserved(ctx, target.ID, nil); err != nil {
			return err
		}
		return webhooks.ErrInvalid
	}
	if len(listed) > maxSampledContainers {
		if err := s.webhooks.MarkUnobserved(ctx, target.ID, nil); err != nil {
			return err
		}
		return webhooks.ErrCapacity
	}
	stacks, e := s.store.List()
	if e != nil {
		if err := s.webhooks.MarkUnobserved(ctx, target.ID, nil); err != nil {
			return err
		}
		return webhooks.ErrInvalid
	}
	blocked := map[string]bool{}
	if recovery, ok := s.store.(store.ManualDeploymentStore); ok {
		intents, err := recovery.ListManualIntents()
		if err != nil {
			if err = s.webhooks.MarkUnobserved(ctx, target.ID, nil); err != nil {
				return err
			}
			return webhooks.ErrInvalid
		}
		for _, i := range intents {
			if !i.Resolved {
				blocked[i.Stack] = true
			}
		}
	} else {
		if err := s.webhooks.MarkUnobserved(ctx, target.ID, nil); err != nil {
			return err
		}
		return webhooks.ErrInvalid
	}
	byName := map[string]*store.Stack{}
	for _, st := range stacks {
		if sample.deploys(st) && !blocked[st.Name] && (st.RemoteGit == nil || (!st.RemoteGit.Enabled && st.RemoteGit.Request == "")) {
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
		if e = observe(base, reported(c.State)); e != nil {
			return e
		}
		inspected, err := sample.inspect(c.ID)
		h := unavailable()
		if err == nil && inspected != nil && inspected.ID == c.ID && inspected.State == c.State {
			h = containerHealth(inspected)
		}
		base.Type = "container.health_changed"
		if e = observe(base, h); e != nil {
			return e
		}
		if st != nil {
			grouped[st.Name] = append(grouped[st.Name], c)
			healths[st.Name] = append(healths[st.Name], h)
		}
	}
	for name, st := range byName {
		// A workspace alone does not attest an execution target. Missing
		// prior membership is invalidated below, never invented as empty.
		if len(grouped[name]) == 0 {
			continue
		}
		base := webhooks.Event{Type: "stack.health_changed", Stack: webhooks.Resource{ID: webhookStackID(st), Name: name, Kind: "stack"}}
		if e = observe(base, aggregateHealth(grouped[name], healths[name])); e != nil {
			return e
		}
	}
	return s.webhooks.MarkUnobserved(ctx, target.ID, seen)
}
