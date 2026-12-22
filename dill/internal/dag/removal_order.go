package dag

import (
	"fmt"
	"sort"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// RemovalOrder orders an existing selection. It never discovers targets or
// authorizes deletion. A nil order preserves label-only and edgeless cleanup.
type RemovalOrder struct {
	services    map[string]*config.Service
	rank        map[string]int
	byContainer map[string]string
	retained    map[string]bool
}

func NewRemovalOrder(cfg *config.DillConfig, stack string) (*RemovalOrder, error) {
	if cfg == nil {
		return nil, nil
	}
	services, err := config.DependencyOrder(cfg.Services)
	if err != nil {
		return nil, err
	}
	o := &RemovalOrder{services: cfg.Services, rank: map[string]int{}, byContainer: map[string]string{}, retained: map[string]bool{}}
	edges := false
	for i, service := range services {
		svc := cfg.Services[service]
		edges = edges || len(svc.DependsOn) > 0
		o.rank[service] = i + 1
		o.byContainer[svc.EffectiveContainerName(stack, service)] = service
	}
	if !edges {
		return nil, nil
	}
	return o, nil
}

// DeclaredService maps a selector before a capture is available (e.g. dry-run).
func (o *RemovalOrder) DeclaredService(container string) string {
	if o == nil {
		return ""
	}
	return o.byContainer[container]
}

func (o *RemovalOrder) SortNames(names []string) {
	if o != nil {
		sort.SliceStable(names, func(i, j int) bool { return o.rank[o.byContainer[names[i]]] > o.rank[o.byContainer[names[j]]] })
	}
}

// Once captured, use the owned service label, not a possibly outdated custom
// container name. Unknown services have no edges; preserve their relative order.
func (o *RemovalOrder) SortResources(resources []orchestrator.OwnedResource) {
	if o != nil {
		sort.SliceStable(resources, func(i, j int) bool { return o.rank[resources[i].Service] > o.rank[resources[j].Service] })
	}
}

// KeepPrerequisites protects even transitive prerequisites after a failed
// capture, stop or removal. Independent branches can still be cleaned up.
func (o *RemovalOrder) KeepPrerequisites(service string) {
	if o == nil || o.services[service] == nil {
		return
	}
	for _, dep := range o.services[service].DependsOn {
		if !o.retained[dep] {
			o.retained[dep] = true
			o.KeepPrerequisites(dep)
		}
	}
}
func (o *RemovalOrder) Check(service string) error {
	if o != nil && o.retained[service] {
		return fmt.Errorf("retaining prerequisite %q: dependent cleanup did not complete", service)
	}
	return nil
}
