package orchestrator

import (
	"context"
	"slices"
	"strings"
	"time"

	podmancontainers "github.com/containers/podman/v5/pkg/bindings/containers"
	podmannetwork "github.com/containers/podman/v5/pkg/bindings/network"
	podmanvolumes "github.com/containers/podman/v5/pkg/bindings/volumes"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
)

var (
	_ OwnedEngine = (*DockerEngine)(nil)
	_ OwnedEngine = (*PodmanEngine)(nil)
)

// users lists the containers, in any state, for which uses is true.
func (d *DockerEngine) users(ctx context.Context, uses func(container.Summary) bool) ([]StoredUser, error) {
	list, err := d.cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, err
	}
	var out []StoredUser
	for _, c := range list {
		if uses(c) {
			name := c.ID
			if len(c.Names) > 0 {
				name = strings.TrimPrefix(c.Names[0], "/")
			}
			out = append(out, StoredUser{c.ID, name})
		}
	}
	return out, nil
}

func (d *DockerEngine) VolumeState(ctx context.Context, name string) (*Stored, error) {
	v, err := d.cli.VolumeInspect(ctx, name)
	if client.IsErrNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	users, err := d.users(ctx, func(c container.Summary) bool {
		return slices.ContainsFunc(c.Mounts, func(m container.MountPoint) bool { return m.Name == v.Name })
	})
	if err != nil {
		return nil, err
	}
	return &Stored{Name: v.Name, Driver: v.Driver, Created: v.CreatedAt, Options: v.Options, Labels: v.Labels, Users: users}, nil
}

func (d *DockerEngine) NetworkState(ctx context.Context, name string) (*Stored, error) {
	n, err := d.cli.NetworkInspect(ctx, name, network.InspectOptions{})
	if client.IsErrNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// An ID asked for as a name, or the start of one, is another network.
	if n.Name != name || n.ID == "" {
		return nil, nil
	}
	users, err := d.users(ctx, func(c container.Summary) bool {
		if c.HostConfig.NetworkMode == n.Name || c.HostConfig.NetworkMode == n.ID {
			return true
		}
		if c.NetworkSettings == nil {
			return false
		}
		for key, e := range c.NetworkSettings.Networks {
			if key == n.Name || e != nil && e.NetworkID == n.ID {
				return true
			}
		}
		return false
	})
	if err != nil {
		return nil, err
	}
	return &Stored{ID: n.ID, Name: n.Name, Driver: n.Driver, Created: n.Created.UTC().Format(time.RFC3339Nano), Options: n.Options, Labels: n.Labels, Users: users}, nil
}

func (d *DockerEngine) DeleteVolume(ctx context.Context, name string) error {
	return d.cli.VolumeRemove(ctx, name, false)
}

func (d *DockerEngine) DeleteNetwork(ctx context.Context, id string) error {
	return d.cli.NetworkRemove(ctx, id)
}

func (p *PodmanEngine) users(ctx context.Context, filters map[string][]string, uses func([]string) bool) ([]StoredUser, error) {
	list, err := podmancontainers.List(ctx, new(podmancontainers.ListOptions).WithAll(true).WithFilters(filters))
	if err != nil {
		return nil, err
	}
	var out []StoredUser
	for _, c := range list {
		if uses(c.Networks) {
			name := c.ID
			if len(c.Names) > 0 {
				name = c.Names[0]
			}
			out = append(out, StoredUser{c.ID, name})
		}
	}
	return out, nil
}

func (p *PodmanEngine) VolumeState(ctx context.Context, name string) (*Stored, error) {
	ctx = p.operationContext(ctx)
	v, err := podmanvolumes.Inspect(ctx, name, nil)
	if podmanNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Podman also finds a volume by the start of its name.
	if v.Name != name {
		return nil, nil
	}
	users, err := p.users(ctx, map[string][]string{"volume": {name}}, func([]string) bool { return true })
	if err != nil {
		return nil, err
	}
	return &Stored{Name: v.Name, Driver: v.Driver, Created: v.CreatedAt.UTC().Format(time.RFC3339Nano), Options: v.Options, Labels: v.Labels, Users: users}, nil
}

func (p *PodmanEngine) NetworkState(ctx context.Context, name string) (*Stored, error) {
	ctx = p.operationContext(ctx)
	n, err := podmannetwork.Inspect(ctx, name, nil)
	if podmanNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if n.Name != name || n.ID == "" {
		return nil, nil
	}
	users, err := p.users(ctx, nil, func(networks []string) bool { return slices.Contains(networks, name) })
	if err != nil {
		return nil, err
	}
	return &Stored{ID: n.ID, Name: n.Name, Driver: n.Driver, Created: n.Created.UTC().Format(time.RFC3339Nano), Options: n.Options, Labels: n.Labels, Users: users}, nil
}

func (p *PodmanEngine) DeleteVolume(ctx context.Context, name string) error {
	return podmanvolumes.Remove(p.operationContext(ctx), name, nil)
}

func (p *PodmanEngine) DeleteNetwork(ctx context.Context, id string) error {
	_, err := podmannetwork.Remove(p.operationContext(ctx), id, nil)
	return err
}
