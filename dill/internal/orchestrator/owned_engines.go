package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	podmancontainers "github.com/containers/podman/v5/pkg/bindings/containers"
	podmannetwork "github.com/containers/podman/v5/pkg/bindings/network"
	podmanvolumes "github.com/containers/podman/v5/pkg/bindings/volumes"
	"github.com/containers/podman/v5/pkg/errorhandling"
	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"
	"github.com/docker/docker/errdefs"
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
	// Podman behind the Docker API also finds a volume by the start of its name.
	if v.Name != name {
		return nil, nil
	}
	users, err := d.users(ctx, func(c container.Summary) bool {
		return slices.ContainsFunc(c.Mounts, func(m container.MountPoint) bool { return m.Name == v.Name })
	})
	if err != nil {
		return nil, err
	}
	out := &Stored{Name: v.Name, Driver: v.Driver, Created: v.CreatedAt, Options: v.Options, Labels: v.Labels, Users: users}
	podman, err := d.behindPodman(ctx)
	if err != nil {
		return nil, err
	}
	if podman {
		all, err := d.volumeNames(ctx)
		if err != nil {
			return nil, err
		}
		out.Longer = longerNames(all, name)
	}
	return out, nil
}

func (d *DockerEngine) behindPodman(ctx context.Context) (bool, error) {
	version, err := d.cli.ServerVersion(ctx)
	if err != nil {
		return false, fmt.Errorf("ask the engine which it is: %w", err)
	}
	return slices.ContainsFunc(version.Components, func(c types.ComponentVersion) bool { return strings.Contains(c.Name, "Podman") }), nil
}

func (d *DockerEngine) volumeNames(ctx context.Context) ([]string, error) {
	list, err := d.cli.VolumeList(ctx, volume.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(list.Volumes))
	for _, v := range list.Volumes {
		out = append(out, v.Name)
	}
	return out, nil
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

func (d *DockerEngine) DeleteVolume(ctx context.Context, name string) (string, error) {
	podman, err := d.behindPodman(ctx)
	if err != nil {
		return err.Error(), nil
	}
	return volumeRemoval{
		podman: podman, list: d.volumeNames, notFound: client.IsErrNotFound, inUse: errdefs.IsConflict,
		remove: func(ctx context.Context) error { return d.cli.VolumeRemove(ctx, name, false) },
	}.run(ctx, name)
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
	all, err := p.volumeNames(ctx)
	if err != nil {
		return nil, err
	}
	return &Stored{Name: v.Name, Driver: v.Driver, Created: v.CreatedAt.UTC().Format(time.RFC3339Nano), Options: v.Options, Labels: v.Labels, Users: users, Longer: longerNames(all, name)}, nil
}

func (p *PodmanEngine) volumeNames(ctx context.Context) ([]string, error) {
	list, err := podmanvolumes.List(p.operationContext(ctx), nil)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(list))
	for _, v := range list {
		out = append(out, v.Name)
	}
	return out, nil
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

func (p *PodmanEngine) DeleteVolume(ctx context.Context, name string) (string, error) {
	return volumeRemoval{
		podman: true, list: p.volumeNames, notFound: podmanNotFound, inUse: podmanConflict,
		remove: func(ctx context.Context) error { return podmanvolumes.Remove(p.removalContext(ctx), name, nil) },
	}.run(ctx, name)
}

func podmanConflict(err error) bool {
	var apiErr *errorhandling.ErrorModel
	return errors.As(err, &apiErr) && apiErr.Code() == http.StatusConflict
}

func (p *PodmanEngine) DeleteNetwork(ctx context.Context, id string) error {
	_, err := podmannetwork.Remove(p.removalContext(ctx), id, nil)
	return err
}
