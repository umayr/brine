// Package takeover finds the containers Dill did not make that hold a stack's
// services, says which cannot be taken over, and keeps the host's record of
// those that were. The stopping and putting back is the deployment's (dag).
package takeover

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Labels Compose puts on its containers.
const (
	projectLabel = "com.docker.compose.project"
	serviceLabel = "com.docker.compose.service"
)

// brineImage is the repository of Brine's and its agent's image.
const brineImage = "ghcr.io/umayr/brine"

// Container is one that gives way to a service of the stack if asked.
type Container struct {
	dag.Taken
	// HostNetwork says that it is in the host's network, so its ports cannot
	// be told from others.
	HostNetwork bool
	// Refused says why it cannot be taken over, or is empty.
	Refused string
}

// Scope is what a deployment is about.
type Scope struct {
	Stack    string
	Config   *config.DillConfig
	Services []string // none is the whole stack
	NoDeps   bool
	// Own is the ID of the container this program runs in, if it does.
	Own string
}

func (s Scope) selected() map[string]*config.Service {
	out := map[string]*config.Service{}
	var add func(string)
	add = func(name string) {
		svc := s.Config.Services[name]
		if svc == nil || out[name] != nil {
			return
		}
		out[name] = svc
		if !s.NoDeps {
			for _, dependency := range svc.DependsOn {
				add(dependency)
			}
		}
	}
	for _, name := range s.Services {
		add(name)
	}
	if len(s.Services) == 0 {
		return s.Config.Services
	}
	return out
}

func foreign(c orchestrator.HostContainer) bool {
	for label := range c.Labels {
		if strings.HasPrefix(label, config.SystemLabelPrefix) {
			return false
		}
	}
	return !orchestrator.IsTakenName(c.Name)
}

// Find lists the containers that hold services of the stack and are not Dill's,
// in the order they started. A service is held by a container with its
// container's name, and by the running containers of its own name in the same
// app: the Compose project that is named as the stack, or has such a name, or
// has a service that publishes the same port from the same image or writes the
// same data at the same path.
func Find(ctx context.Context, engine orchestrator.Engine, s Scope) ([]Container, error) {
	all, err := engine.ListHostContainers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	if !slices.ContainsFunc(all, foreign) {
		return nil, nil
	}
	published, err := engine.ListPublishedPorts(ctx)
	if err != nil {
		return nil, fmt.Errorf("list published ports: %w", err)
	}
	services := s.selected()
	names := map[string]string{} // container name to service
	mounts := map[string][]config.VolumeMount{}
	for name, svc := range services {
		names[svc.EffectiveContainerName(s.Stack, name)] = name
		if mounts[name], err = svc.NormalizedVolumes(); err != nil {
			return nil, fmt.Errorf("service %q: %w", name, err)
		}
	}
	held := map[string]string{} // container ID to service
	apps := map[string]bool{s.Stack: true}
	for _, c := range all {
		if !foreign(c) {
			continue
		}
		project := c.Labels[projectLabel]
		if service := names[c.Name]; service != "" {
			held[c.ID] = service
			apps[project] = true
			continue
		}
		service := c.Labels[serviceLabel]
		if svc := services[service]; svc != nil && c.Running &&
			(samePort(c, svc, published) || sameData(c, mounts[service], s.Stack)) {
			apps[project] = true
		}
	}
	delete(apps, "")
	for _, c := range all {
		service := c.Labels[serviceLabel]
		if foreign(c) && c.Running && held[c.ID] == "" && services[service] != nil && apps[c.Labels[projectLabel]] {
			held[c.ID] = service
		}
	}
	var out []Container
	for _, c := range all {
		service := held[c.ID]
		if service == "" {
			continue
		}
		item := Container{Taken: dag.Taken{ID: c.ID, Name: c.Name, Service: service,
			New: services[service].EffectiveContainerName(s.Stack, service), Project: c.Labels[projectLabel],
			Running: c.Running, Restart: c.Restart, Retries: c.RestartRetries, Stop: c.StopTimeout},
			HostNetwork: c.NetworkMode == "host"}
		item.Refused = refusal(s, c, service, mounts[service], all, held)
		out = append(out, item)
	}
	started := map[string]orchestrator.HostContainer{}
	for _, c := range all {
		started[c.ID] = c
	}
	slices.SortFunc(out, func(a, b Container) int {
		return cmp.Or(started[a.ID].StartedAt.Compare(started[b.ID].StartedAt), strings.Compare(a.Name, b.Name))
	})
	return out, nil
}

// refusal says why a container cannot be taken over.
func refusal(s Scope, c orchestrator.HostContainer, service string, mounts []config.VolumeMount, all []orchestrator.HostContainer, held map[string]string) string {
	for _, other := range all {
		if s.Own != "" && other.ID == s.Own && (c.ID == s.Own || repository(c.Image) == repository(other.Image)) {
			return "Brine or its agent runs in it"
		}
	}
	if repository(c.Image) == brineImage {
		return "Brine or its agent runs in it"
	}
	if unit := orchestrator.SystemdUnit(c.Labels); unit != "" {
		return "the systemd unit " + unit + " runs it: stop and disable that unit first"
	}
	if c.AutoRemove {
		return "it was started with --rm, so it would be gone once stopped"
	}
	for _, other := range all {
		if owner, ok := networkOwner(c, all); ok && held[owner.ID] == "" && other.ID == owner.ID {
			return "it uses the network of " + owner.Name + ", which is not taken over"
		}
		if owner, ok := networkOwner(other, all); ok && owner.ID == c.ID && held[other.ID] == "" {
			return other.Name + " uses its network and is not taken over"
		}
		if other.Name == orchestrator.TakenName(c.Name) {
			return "an earlier take-over kept a container as " + other.Name + ": remove it first"
		}
		if other.Labels["dill.stack"] == s.Stack && other.Labels["dill.service"] == service {
			return "service " + service + " already has a container of this stack, " + other.Name
		}
	}
	if strings.HasPrefix(c.NetworkMode, "container:") {
		if _, ok := networkOwner(c, all); !ok {
			return "it uses the network of a container that is not there"
		}
	}
	for _, m := range c.Mounts {
		if m.Type == "volume" && orchestrator.Unnamed(m.Source) && !slices.ContainsFunc(mounts, func(want config.VolumeMount) bool {
			return want.Type == "volume" && want.EngineName(s.Stack) == m.Source
		}) {
			return "the data in its unnamed volume at " + m.Target + " would not be in the new container: name the volume " + m.Source + " in the recipe"
		}
	}
	for _, phase := range []string{"beforeUp", "afterUp"} {
		if jobs := config.MatchedJobs(s.Config.Services[service].Hooks, phase, "create"); len(jobs) > 0 {
			return "service " + service + " runs job " + jobs[0] + ", whose effects would stay if the take-over failed"
		}
	}
	return ""
}

// networkOwner is the container whose network another is in.
func networkOwner(c orchestrator.HostContainer, all []orchestrator.HostContainer) (orchestrator.HostContainer, bool) {
	of, ok := strings.CutPrefix(c.NetworkMode, "container:")
	if !ok || of == "" {
		return orchestrator.HostContainer{}, false
	}
	for _, other := range all {
		if other.ID == of || other.Name == of || len(of) >= 12 && strings.HasPrefix(other.ID, of) {
			return other, true
		}
	}
	return orchestrator.HostContainer{}, false
}

// samePort reports that a container publishes a port the service wants, from
// the same image whatever its tag.
func samePort(c orchestrator.HostContainer, svc *config.Service, published []orchestrator.PublishedPort) bool {
	if repository(c.Image) != repository(svc.Image) {
		return false
	}
	ports, err := config.NormalizePorts(svc.Ports)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(ports, func(p config.PortBinding) bool {
		n, err := strconv.Atoi(p.Published)
		return err == nil && slices.ContainsFunc(published, func(held orchestrator.PublishedPort) bool {
			return held.Container == c.Name && held.Port == n && held.Protocol == p.Protocol
		})
	})
}

// sameData reports that a container writes a volume or folder at the path the
// service does. A socket is not data.
func sameData(c orchestrator.HostContainer, mounts []config.VolumeMount, stack string) bool {
	return slices.ContainsFunc(c.Mounts, func(had config.VolumeMount) bool {
		return !had.ReadOnly && !strings.HasSuffix(had.Source, ".sock") && slices.ContainsFunc(mounts, func(want config.VolumeMount) bool {
			return !want.ReadOnly && want.Type == had.Type && want.Type != "tmpfs" &&
				want.EngineName(stack) == had.Source && path.Clean(want.Target) == path.Clean(had.Target)
		})
	})
}

// repository is an image reference without its tag and digest, and without
// what Docker leaves out of one.
func repository(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.LastIndexByte(ref, ':'); i > strings.LastIndexByte(ref, '/') {
		ref = ref[:i]
	}
	ref = strings.TrimPrefix(ref, "docker.io/")
	return strings.TrimPrefix(ref, "library/")
}

// ErrChanged means that what was asked to be taken over is not what holds the
// stack's services now.
var ErrChanged = errors.New("the containers to take over are not those that were reviewed")

// Refused is a container that was asked for and cannot be taken over.
type Refused struct{ Name, Service, Why string }

func (e *Refused) Error() string { return "cannot take over " + e.Name + ": " + e.Why }

// Choose turns the IDs that were asked for into what is taken over. They must
// be all that hold the stack's services: one left running beside the new one
// could write the same data.
func Choose(found []Container, ids []string) ([]dag.Taken, error) {
	asked := map[string]bool{}
	for _, id := range ids {
		asked[id] = true
	}
	var out []dag.Taken
	for _, c := range found {
		if !asked[c.ID] {
			return nil, ErrChanged
		}
		delete(asked, c.ID)
		out = append(out, c.Taken)
	}
	if len(asked) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrChanged, strings.Join(slices.Sorted(maps.Keys(asked)), ", "))
	}
	for _, c := range found {
		if c.Refused != "" {
			return nil, &Refused{Name: c.Name, Service: c.Service, Why: c.Refused}
		}
	}
	return out, nil
}
