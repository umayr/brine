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
	"time"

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
	Image   string
	// Data are the volumes and folders it writes, each as "volume x at /y".
	Data []string
}

// Scope is what a deployment is about.
type Scope struct {
	Stack    string
	Config   *config.DillConfig
	Services []string // none is the whole stack
	NoDeps   bool
	// Own is the ID of the container this program runs in, if it does.
	Own string
	// Timeout is the time the deployment has, which stopping them must fit in.
	Timeout time.Duration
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

// creates reports that the stack has no container of the service yet.
func (s Scope) creates(service string, all []orchestrator.HostContainer) bool {
	return !slices.ContainsFunc(all, func(c orchestrator.HostContainer) bool {
		return c.Labels["dill.stack"] == s.Stack && c.Labels["dill.service"] == service
	})
}

// Made are the containers a take-over creates, one for each service that has
// none of the stack's yet, what it depends on before it.
func (s Scope) Made(ctx context.Context, engine orchestrator.Engine) ([]dag.Made, error) {
	all, err := engine.ListHostContainers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	services := s.selected()
	seen := map[string]bool{}
	var out []dag.Made
	var add func(string)
	add = func(name string) {
		svc := services[name]
		if svc == nil || seen[name] {
			return
		}
		seen[name] = true
		for _, dependency := range append(slices.Clone(svc.DependsOn), svc.NetworkOwner) {
			add(dependency)
		}
		if s.creates(name, all) {
			out = append(out, dag.Made{Service: name, Name: svc.EffectiveContainerName(s.Stack, name)})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(services)) {
		add(name)
	}
	return out, nil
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
// in the order they started:
//
//   - one with the container name of a service;
//   - a running one of a service's name in the same app: a Compose project that
//     has a container with such a name, or whose service writes the same data as
//     the recipe's, publishes the same port from the same image, or, when the
//     project is named as the stack, has its image or its port;
//   - any other running one that writes a volume or folder which a service that
//     has no container yet writes too. It cannot be taken over.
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
	kept, err := volumeFolders(ctx, engine, s.Stack, mounts)
	if err != nil {
		return nil, err
	}
	// written is what a container writes of the service's data, or "".
	written := func(c orchestrator.HostContainer, service string) string {
		for _, had := range c.Mounts {
			if writes(had) && slices.ContainsFunc(mounts[service], func(want config.VolumeMount) bool {
				return overlaps(had, want, s.Stack, kept)
			}) {
				return describe(had)
			}
		}
		return ""
	}
	held := map[string]string{}   // container ID to service
	others := map[string]string{} // container ID to the data it writes, when no service replaces it
	apps := map[string]bool{}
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
		svc := services[service]
		if svc == nil || !c.Running {
			continue
		}
		port := samePort(c, svc, published)
		image := repository(c.Image) == repository(svc.Image)
		if written(c, service) != "" || port && image || project == s.Stack && (port || image) {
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
	for _, c := range all {
		if !foreign(c) || !c.Running || held[c.ID] != "" || s.runsBrine(c, all) {
			continue
		}
		for _, service := range slices.Sorted(maps.Keys(services)) {
			if data := written(c, service); data != "" && s.creates(service, all) {
				held[c.ID], others[c.ID] = service, data
				break
			}
		}
	}
	var out []Container
	longest, total := -1, time.Duration(0)
	for _, c := range all {
		service := held[c.ID]
		if service == "" {
			continue
		}
		item := Container{Taken: dag.Taken{ID: c.ID, Name: c.Name, Service: service,
			New: services[service].EffectiveContainerName(s.Stack, service), Project: c.Labels[projectLabel],
			Running: c.Running, Restart: c.Restart, Retries: c.RestartRetries, Stop: c.StopTimeout},
			HostNetwork: c.NetworkMode == "host", Image: c.Image}
		for _, m := range c.Mounts {
			if writes(m) {
				item.Data = append(item.Data, describe(m)+" at "+m.Target)
			}
		}
		slices.Sort(item.Data)
		if data := others[c.ID]; data != "" {
			item.Refused = "it writes " + data + ", which service " + service + " writes too, and no service of the recipe replaces it: stop it, or add it to the recipe"
		} else {
			item.Refused = refusal(s, c, service, mounts[service], all, held)
		}
		total += max(c.StopTimeout, 0)
		out = append(out, item)
		if i := len(out) - 1; longest < 0 || c.StopTimeout > out[longest].Stop {
			longest = i
		}
	}
	// They are stopped one after another, and that has to fit.
	if s.Timeout > 0 && total > s.Timeout && out[longest].Refused == "" {
		out[longest].Refused = fmt.Sprintf("stopping it may take %s, and all of them %s, which does not fit in the %s the deployment has: raise the timeout, or lower the stop time",
			out[longest].Stop, total, s.Timeout)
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

// runsBrine reports the container this program runs in, and any of Brine's.
func (s Scope) runsBrine(c orchestrator.HostContainer, all []orchestrator.HostContainer) bool {
	for _, other := range all {
		if s.Own != "" && other.ID == s.Own && (c.ID == s.Own || repository(c.Image) == repository(other.Image)) {
			return true
		}
	}
	return repository(c.Image) == brineImage
}

// refusal says why a container cannot be taken over.
func refusal(s Scope, c orchestrator.HostContainer, service string, mounts []config.VolumeMount, all []orchestrator.HostContainer, held map[string]string) string {
	if s.runsBrine(c, all) {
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
	if c.StopTimeout == orchestrator.NoStopLimit {
		return "it has no limit on how long it may take to stop: give it a stop time"
	}
	// The new container has to find what it wrote where it wrote it.
	for _, had := range c.Mounts {
		if !writes(had) || had.Type == "bind" && runtimeFolder(had.Source) {
			continue
		}
		if !slices.ContainsFunc(mounts, func(want config.VolumeMount) bool {
			return want.Type == had.Type && path.Clean(want.Target) == path.Clean(had.Target) && source(want, s.Stack) == had.Source
		}) {
			what := describe(had)
			if had.Type == "volume" && anonymous(had.Source) {
				what = "unnamed " + what
			}
			return fmt.Sprintf("its data in %s would not be in the new container: mount that %s at %s in service %s of the recipe",
				what, kindWord(had), had.Target, service)
		}
	}
	created := s.selected()
	for _, name := range slices.Sorted(maps.Keys(created)) {
		for _, phase := range []string{"beforeUp", "afterUp"} {
			if jobs := config.MatchedJobs(created[name].Hooks, phase, "create"); len(jobs) > 0 {
				return "service " + name + " runs job " + jobs[0] + ", whose effects would stay if the take-over failed"
			}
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

// samePort reports that a container publishes a port the service wants.
func samePort(c orchestrator.HostContainer, svc *config.Service, published []orchestrator.PublishedPort) bool {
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

// writes reports a mount that keeps data a container writes: a socket and a
// tmpfs are none.
func writes(m config.VolumeMount) bool {
	return !m.ReadOnly && m.Type != "tmpfs" && !strings.HasSuffix(m.Source, ".sock")
}

// runtimeFolder reports a folder the kernel or a running program makes, so that
// nothing in it has to be found again.
func runtimeFolder(folder string) bool {
	return orchestrator.SystemFolder(folder) && !within("/etc", folder) && !within("/usr", folder)
}

// source is a mount's volume by its engine name, or its folder.
func source(m config.VolumeMount, stack string) string {
	if m.Type == "volume" {
		return m.EngineName(stack)
	}
	return path.Clean(m.Source)
}

func kindWord(m config.VolumeMount) string {
	if m.Type == "volume" {
		return "volume"
	}
	return "folder"
}

// anonymous reports the name an engine gives a volume it was given none for.
func anonymous(volume string) bool {
	return len(volume) == 64 && strings.Trim(volume, "0123456789abcdef") == ""
}

func describe(m config.VolumeMount) string { return kindWord(m) + " " + m.Source }

// within reports that a path is the folder, or inside it.
func within(folder, p string) bool {
	folder = path.Clean(folder)
	return p == folder || strings.HasPrefix(p, strings.TrimSuffix(folder, "/")+"/")
}

// volumeFolders are where the engine keeps the volumes the recipe mounts, by
// name. A volume that is not there yet has none.
func volumeFolders(ctx context.Context, engine orchestrator.Engine, stack string, mounts map[string][]config.VolumeMount) (map[string]string, error) {
	out := map[string]string{}
	for _, list := range mounts {
		for _, m := range list {
			name := m.EngineName(stack)
			if _, seen := out[name]; seen || m.Type != "volume" || name == "" {
				continue
			}
			v, err := engine.InspectVolume(ctx, name)
			if err != nil {
				return nil, fmt.Errorf("inspect volume %s: %w", name, err)
			}
			out[name] = ""
			if v != nil {
				out[name] = v.Mountpoint
			}
		}
	}
	return out, nil
}

// overlaps reports that what a container writes through had is what the recipe's
// mount writes: the same volume, the same folder, or one inside the other. A
// folder of the system is shared as a rule.
func overlaps(had, want config.VolumeMount, stack string, volumes map[string]string) bool {
	if !writes(want) {
		return false
	}
	switch {
	case had.Type == "volume":
		return want.Type == "volume" && want.EngineName(stack) == had.Source
	case orchestrator.SystemFolder(had.Source):
		return false
	case want.Type == "volume":
		// Into the volume's own folder, not one that merely holds all volumes.
		folder := volumes[want.EngineName(stack)]
		return folder != "" && within(folder, had.Source)
	default:
		to := path.Clean(want.Source)
		return !orchestrator.SystemFolder(to) && (within(to, had.Source) || within(had.Source, to))
	}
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
	// What cannot be taken over refuses all of it, whatever was asked.
	for _, c := range found {
		if c.Refused != "" && len(asked) > 0 {
			return nil, &Refused{Name: c.Name, Service: c.Service, Why: c.Refused}
		}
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
	return out, nil
}
