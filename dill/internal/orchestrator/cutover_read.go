package orchestrator

import (
	"context"
	"sort"
	"strings"

	"github.com/containers/podman/v5/pkg/bindings/containers"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/umayr/brine/dill/internal/config"
)

// VolumeInfo is the inspected identity of an engine volume.
type VolumeInfo struct {
	Name, Driver string
	Options      map[string]string
	Labels       map[string]string
	Mountpoint   string // where the engine keeps it, on the engine's host
}

// NetworkInfo is the inspected identity of an engine network.
type NetworkInfo struct {
	Name, Driver string
	Internal     bool
	Labels       map[string]string
}

// PublishedPort is one host port bound by a running container. Port is a
// single host port; ranges are expanded by the adapter.
type PublishedPort struct {
	Container string
	Labels    map[string]string
	HostIP    string
	Port      int
	Protocol  string
}

// ComposeMount is a volume or bind mount of a running Compose container, or of
// one a systemd unit runs. Name is the volume's and Source the bind's. Unit is
// set for the latter, which has no Project and takes its Service from the unit.
type ComposeMount struct {
	Container, Project, Service string
	Unit                        string
	Type, Name, Source          string
	ReadOnly                    bool
}

// systemdUnitLabel is what Podman puts on a container that a systemd unit runs,
// such as a Quadlet one.
const systemdUnitLabel = "PODMAN_SYSTEMD_UNIT"

// owned is who runs a container that is not Dill's: a Compose project or a
// systemd unit. ok is false for one that neither runs.
func owned(of ProjectContainer, labels map[string]string) (m ComposeMount, ok bool) {
	if project := labels[composeProjectLabel]; project != "" {
		return ComposeMount{Container: of.Name, Project: project, Service: of.Service}, true
	}
	unit := labels[systemdUnitLabel]
	for label := range labels {
		if strings.HasPrefix(label, "dill.") {
			return m, false
		}
	}
	return ComposeMount{Container: of.Name, Unit: unit, Service: strings.TrimSuffix(unit, ".service")}, unit != ""
}

// ListComposeMounts lists the mounts of the running containers that Compose or
// a systemd unit runs. Read-only.
func (d *DockerEngine) ListComposeMounts(ctx context.Context) ([]ComposeMount, error) {
	cs, err := d.cli.ContainerList(ctx, container.ListOptions{})
	if err != nil {
		return nil, err
	}
	var out []ComposeMount
	for _, c := range cs {
		owner, ok := owned(projectContainer(c.ID, c.Names, c.Labels, c.State), c.Labels)
		if !ok {
			continue
		}
		for _, m := range c.Mounts {
			owner.Type, owner.Name, owner.Source, owner.ReadOnly = string(m.Type), m.Name, m.Source, !m.RW
			out = append(out, owner)
		}
	}
	return out, nil
}

// ListComposeMounts lists the mounts of the running containers that Compose or
// a systemd unit runs. Read-only.
func (p *PodmanEngine) ListComposeMounts(ctx context.Context) ([]ComposeMount, error) {
	list, err := containers.List(p.operationContext(ctx), &containers.ListOptions{})
	if err != nil {
		return nil, err
	}
	var out []ComposeMount
	for _, c := range list {
		owner, ok := owned(projectContainer(c.ID, c.Names, c.Labels, c.State), c.Labels)
		if !ok {
			continue
		}
		// The list gives only where a container's mounts are.
		data, err := containers.Inspect(p.operationContext(ctx), c.ID, nil)
		if podmanNotFound(err) {
			continue // gone since the list, so it writes nothing
		}
		if err != nil {
			return nil, err
		}
		for _, m := range data.Mounts {
			owner.Type, owner.Name, owner.Source, owner.ReadOnly = m.Type, m.Name, m.Source, !m.RW
			out = append(out, owner)
		}
	}
	return out, nil
}

// ProjectContainer is one container of a Compose project, running or not.
type ProjectContainer struct {
	Name, Service string
	// Active is false only for a container that is not executing: created,
	// exited or dead. Paused and restarting containers are active.
	Active bool
}

const (
	composeProjectLabel = "com.docker.compose.project"
	composeServiceLabel = "com.docker.compose.service"
)

func projectContainer(id string, names []string, labels map[string]string, state string) ProjectContainer {
	c := ProjectContainer{Name: id, Service: labels[composeServiceLabel], Active: true}
	if len(names) > 0 {
		c.Name = strings.TrimPrefix(names[0], "/")
	}
	switch state {
	case "created", "configured", "initialized", "exited", "stopped", "dead":
		c.Active = false
	}
	return c
}

// ListComposeContainers lists every container labelled with the Compose
// project. Read-only.
func (d *DockerEngine) ListComposeContainers(ctx context.Context, project string) ([]ProjectContainer, error) {
	cs, err := d.cli.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", composeProjectLabel+"="+project))})
	if err != nil {
		return nil, err
	}
	out := make([]ProjectContainer, 0, len(cs))
	for _, c := range cs {
		out = append(out, projectContainer(c.ID, c.Names, c.Labels, c.State))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ListComposeContainers lists every container labelled with the Compose
// project. Read-only.
func (p *PodmanEngine) ListComposeContainers(ctx context.Context, project string) ([]ProjectContainer, error) {
	all := true
	list, err := containers.List(p.operationContext(ctx), &containers.ListOptions{All: &all, Filters: map[string][]string{"label": {composeProjectLabel + "=" + project}}})
	if err != nil {
		return nil, err
	}
	out := make([]ProjectContainer, 0, len(list))
	for _, c := range list {
		out = append(out, projectContainer(c.ID, c.Names, c.Labels, c.State))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// CheckManagedVolume applies the rules a managed custom declaration enforces
// on an existing volume without mutating anything.
func CheckManagedVolume(name, stack string, d config.VolumeDeclaration, v VolumeInfo) error {
	return checkManagedVolume(name, stack, d, &volumeEvidence{name: v.Name, driver: v.Driver, opts: v.Options, labels: v.Labels, mountpoint: v.Mountpoint})
}

// InspectVolume returns nil, nil when the volume does not exist. Read-only.
func (d *DockerEngine) InspectVolume(ctx context.Context, name string) (*VolumeInfo, error) {
	return volumeInfo(d.inspectDeclaration(ctx, name))
}

// InspectVolume returns nil, nil when the volume does not exist. Read-only.
func (p *PodmanEngine) InspectVolume(ctx context.Context, name string) (*VolumeInfo, error) {
	return volumeInfo(p.inspectDeclaration(ctx, name))
}

func volumeInfo(v *volumeEvidence, err error) (*VolumeInfo, error) {
	if err != nil || v == nil {
		return nil, err
	}
	return &VolumeInfo{Name: v.name, Driver: v.driver, Options: v.opts, Labels: v.labels, Mountpoint: v.mountpoint}, nil
}

// InspectNetwork returns nil, nil when the network does not exist. Read-only.
func (d *DockerEngine) InspectNetwork(ctx context.Context, name string) (*NetworkInfo, error) {
	return networkInfo(d.inspectDeclaredNetwork(ctx, name))
}

// InspectNetwork returns nil, nil when the network does not exist. Read-only.
func (p *PodmanEngine) InspectNetwork(ctx context.Context, name string) (*NetworkInfo, error) {
	return networkInfo(p.inspectDeclaredNetwork(ctx, name))
}

func networkInfo(n *networkEvidence, err error) (*NetworkInfo, error) {
	if err != nil || n == nil {
		return nil, err
	}
	return &NetworkInfo{Name: n.name, Driver: n.driver, Internal: n.internal, Labels: n.labels}, nil
}

// ListPublishedPorts lists host ports bound by running containers. Read-only.
func (d *DockerEngine) ListPublishedPorts(ctx context.Context) ([]PublishedPort, error) {
	cs, err := d.cli.ContainerList(ctx, container.ListOptions{})
	if err != nil {
		return nil, err
	}
	var out []PublishedPort
	for _, c := range cs {
		name := c.ID
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		for _, p := range c.Ports {
			if p.PublicPort == 0 {
				continue
			}
			out = append(out, PublishedPort{Container: name, Labels: c.Labels, HostIP: p.IP, Port: int(p.PublicPort), Protocol: strings.ToLower(p.Type)})
		}
	}
	sortPublished(out)
	return out, nil
}

// ListPublishedPorts lists host ports bound by running containers. Read-only.
func (p *PodmanEngine) ListPublishedPorts(ctx context.Context) ([]PublishedPort, error) {
	list, err := containers.List(p.operationContext(ctx), &containers.ListOptions{})
	if err != nil {
		return nil, err
	}
	var out []PublishedPort
	for _, c := range list {
		name := c.ID
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		for _, m := range c.Ports {
			if m.HostPort == 0 {
				continue
			}
			span := int(m.Range)
			if span < 1 {
				span = 1
			}
			protocols := strings.Split(m.Protocol, ",")
			for _, proto := range protocols {
				proto = strings.ToLower(strings.TrimSpace(proto))
				if proto == "" {
					proto = "tcp"
				}
				for i := 0; i < span; i++ {
					out = append(out, PublishedPort{Container: name, Labels: c.Labels, HostIP: m.HostIP, Port: int(m.HostPort) + i, Protocol: proto})
				}
			}
		}
	}
	sortPublished(out)
	return out, nil
}

func sortPublished(ports []PublishedPort) {
	sort.SliceStable(ports, func(i, j int) bool {
		a, b := ports[i], ports[j]
		if a.Port != b.Port {
			return a.Port < b.Port
		}
		if a.Protocol != b.Protocol {
			return a.Protocol < b.Protocol
		}
		if a.Container != b.Container {
			return a.Container < b.Container
		}
		return a.HostIP < b.HostIP
	})
}
