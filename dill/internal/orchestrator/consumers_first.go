package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/containers/podman/v5/pkg/bindings/containers"
	"github.com/docker/docker/api/types/container"
)

// NetworkConsumer is a container that uses the network of another.
type NetworkConsumer struct {
	ID, Name string
	Owner    string // the other's ID or name
	Labels   map[string]string
}

// sharedNetwork is the ID or name of the container whose network a container of
// this mode shares, or empty if it has its own.
func sharedNetwork(mode string) string {
	ref, _ := strings.CutPrefix(mode, "container:")
	if ref == mode {
		return ""
	}
	return ref
}

// NetworkConsumers lists every container on the engine that uses another's
// network, running or not.
func (d *DockerEngine) NetworkConsumers(ctx context.Context) ([]NetworkConsumer, error) {
	list, err := d.cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("listing containers: %w", err)
	}
	var out []NetworkConsumer
	for _, c := range list {
		if owner := sharedNetwork(c.HostConfig.NetworkMode); owner != "" {
			name := c.ID
			if len(c.Names) > 0 {
				name = strings.TrimPrefix(c.Names[0], "/")
			}
			out = append(out, NetworkConsumer{ID: c.ID, Name: name, Owner: owner, Labels: c.Labels})
		}
	}
	return out, nil
}

// NetworkConsumers is DockerEngine.NetworkConsumers for Podman, whose list does
// not say the network mode.
func (p *PodmanEngine) NetworkConsumers(ctx context.Context) ([]NetworkConsumer, error) {
	all := true
	list, err := containers.List(p.operationContext(ctx), &containers.ListOptions{All: &all})
	if err != nil {
		return nil, fmt.Errorf("listing containers: %w", err)
	}
	var out []NetworkConsumer
	for _, c := range list {
		name := c.ID
		if len(c.Names) > 0 {
			name = c.Names[0]
		}
		data, err := containers.Inspect(p.operationContext(ctx), c.ID, nil)
		if podmanNotFound(err) {
			continue
		}
		if err == nil && data.HostConfig == nil {
			err = errors.New("the engine says nothing of its network")
		}
		if err != nil {
			return nil, &ResourceError{"inspect the network of", name, c.ID, err}
		}
		if owner := sharedNetwork(data.HostConfig.NetworkMode); owner != "" {
			out = append(out, NetworkConsumer{ID: c.ID, Name: name, Owner: owner, Labels: c.Labels})
		}
	}
	return out, nil
}

// ConsumersOf lists the containers that use the network of one of owners, each
// with that one's ID as its Owner.
func ConsumersOf(ctx context.Context, engine interface {
	NetworkConsumers(context.Context) ([]NetworkConsumer, error)
}, owners []OwnedResource) ([]NetworkConsumer, error) {
	if len(owners) == 0 {
		return nil, nil
	}
	all, err := engine.NetworkConsumers(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading who uses whose network: %w", err)
	}
	byRef := map[string]string{}
	for _, r := range owners {
		byRef[r.ID], byRef[r.Name] = r.ID, r.ID
	}
	var out []NetworkConsumer
	for _, c := range all {
		if id, ok := byRef[c.Owner]; ok {
			c.Owner = id
			out = append(out, c)
		}
	}
	return out, nil
}

// consumersFirst moves a container that shares the network of another one in
// front of it, and keeps the order otherwise. It is for a removal that has no
// recipe to order it: an engine can refuse to remove an owner that still has
// consumers.
func consumersFirst(resources []OwnedResource, lives map[string]*LiveConfig) {
	byRef := map[string]string{}
	for _, r := range resources {
		byRef[r.ID], byRef[r.Name] = r.ID, r.ID
	}
	depth := func(id string) int {
		seen := map[string]bool{}
		n := 0
		for !seen[id] {
			seen[id] = true
			live := lives[id]
			if live == nil {
				break
			}
			owner, ok := byRef[sharedNetwork(live.NetworkMode)]
			if !ok {
				break
			}
			id = owner
			n++
		}
		return n
	}
	slices.SortStableFunc(resources, func(a, b OwnedResource) int { return depth(b.ID) - depth(a.ID) })
}

// ConsumerStays is why nothing is changed: c uses the network of owner, which is
// to be removed or replaced, and c is not.
func ConsumerStays(stack string, c NetworkConsumer, owner string) error {
	if c.Labels["dill.managed"] != "true" || c.Labels["dill.stack"] != stack {
		return fmt.Errorf("%w: container %q uses the network of %q and does not belong to stack %q; nothing was changed", ErrOwnershipConflict, c.Name, owner, stack)
	}
	return fmt.Errorf("container %q uses the network of %q and is not removed or replaced with it; nothing was changed", c.Name, owner)
}
