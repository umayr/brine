package orchestrator

import (
	"context"
	"sort"
	"strings"

	"github.com/containers/podman/v5/pkg/bindings/containers"
	"github.com/docker/docker/api/types/container"
	"github.com/umayr/dill/internal/config"
)

// VolumeInfo is the inspected identity of an engine volume.
type VolumeInfo struct {
	Name, Driver string
	Options      map[string]string
	Labels       map[string]string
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

// CheckManagedVolume applies the rules a managed custom declaration enforces
// on an existing volume without mutating anything.
func CheckManagedVolume(name, stack string, d config.VolumeDeclaration, v VolumeInfo) error {
	return checkManagedVolume(name, stack, d, &volumeEvidence{name: v.Name, driver: v.Driver, opts: v.Options, labels: v.Labels})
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
	return &VolumeInfo{Name: v.name, Driver: v.driver, Options: v.opts, Labels: v.labels}, nil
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
