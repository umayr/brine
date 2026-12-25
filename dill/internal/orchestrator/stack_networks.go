package orchestrator

import (
	"context"
	"slices"

	podmannetwork "github.com/containers/podman/v5/pkg/bindings/network"
	"github.com/docker/docker/api/types/filters"
	dockertypes "github.com/docker/docker/api/types/network"
)

// StackNetworks names a stack's networks in order.
func StackNetworks(ctx context.Context, engine Engine, stack string) ([]string, error) {
	names, err := engine.ListStackNetworks(ctx, stack)
	slices.Sort(names)
	return names, err
}

func (d *DockerEngine) ListStackNetworks(ctx context.Context, stack string) ([]string, error) {
	f := filters.NewArgs(filters.Arg("label", "dill.stack="+stack), filters.Arg("label", "dill.managed=true"))
	list, err := d.cli.NetworkList(ctx, dockertypes.ListOptions{Filters: f})
	if err != nil {
		return nil, err
	}
	var names []string
	for _, n := range list {
		names = append(names, n.Name)
	}
	return names, nil
}

func (p *PodmanEngine) ListStackNetworks(ctx context.Context, stack string) ([]string, error) {
	opts := new(podmannetwork.ListOptions).WithFilters(map[string][]string{
		"label": {"dill.stack=" + stack, "dill.managed=true"},
	})
	list, err := podmannetwork.List(p.operationContext(ctx), opts)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, n := range list {
		names = append(names, n.Name)
	}
	return names, nil
}
