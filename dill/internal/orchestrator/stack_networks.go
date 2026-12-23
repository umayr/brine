package orchestrator

import (
	"context"
	"slices"

	podmannetwork "github.com/containers/podman/v5/pkg/bindings/network"
	"github.com/docker/docker/api/types/filters"
	dockertypes "github.com/docker/docker/api/types/network"
)

// NetworkLister is an engine that can name the networks Dill manages for a
// stack: its own and the declared ones.
type NetworkLister interface {
	ListStackNetworks(context.Context, string) ([]string, error)
}

// StackNetworks names a stack's networks, its own and the declared ones, or
// none for an engine that cannot list them.
func StackNetworks(ctx context.Context, engine any, stack string) ([]string, error) {
	lister, ok := engine.(NetworkLister)
	if !ok {
		return nil, nil
	}
	names, err := lister.ListStackNetworks(ctx, stack)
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
