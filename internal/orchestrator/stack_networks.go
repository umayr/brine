package orchestrator

import (
	"context"
	"slices"

	podmannetwork "github.com/containers/podman/v5/pkg/bindings/network"
	"github.com/docker/docker/api/types/filters"
	dockertypes "github.com/docker/docker/api/types/network"
)

// NetworkLister is an engine that can name the declared networks Dill manages
// for a stack. The stack's own network is not one of them.
type NetworkLister interface {
	ListStackNetworks(context.Context, string) ([]string, error)
}

// StackNetworks names a stack's declared networks, or none for an engine that
// cannot list them.
func StackNetworks(ctx context.Context, engine any, stack string) ([]string, error) {
	lister, ok := engine.(NetworkLister)
	if !ok {
		return nil, nil
	}
	return lister.ListStackNetworks(ctx, stack)
}

func declaredOnly(names []string, stack string) []string {
	names = slices.DeleteFunc(names, func(name string) bool { return name == stack })
	slices.Sort(names)
	return names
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
	return declaredOnly(names, stack), nil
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
	return declaredOnly(names, stack), nil
}
