package dag

import (
	"fmt"
	"slices"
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
	owners      map[string][]string // service to those whose network it uses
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

// Share adds what the engine says of the containers: uses has each consumer's ID
// with its owner's. The consumer is removed first, whatever the recipe says of
// the two, and keeps its owner as a dependent does. Resources are reordered
// where that asks for it. Without any use the order is returned as it is.
func (o *RemovalOrder) Share(resources []orchestrator.OwnedResource, uses map[string]string) *RemovalOrder {
	if len(uses) == 0 {
		return o
	}
	if o == nil {
		o = &RemovalOrder{retained: map[string]bool{}}
	}
	o.owners = map[string][]string{}
	for _, c := range resources {
		for _, owner := range resources {
			if uses[c.ID] == owner.ID {
				o.owners[c.Service] = append(o.owners[c.Service], owner.Service)
			}
		}
	}
	rest := slices.Clone(resources)
	// next is the first of the rest that nothing left has to go before.
	next := func(recipe bool) int {
		return slices.IndexFunc(rest, func(r orchestrator.OwnedResource) bool {
			return !slices.ContainsFunc(rest, func(c orchestrator.OwnedResource) bool {
				return c.ID != r.ID && (uses[c.ID] == r.ID || recipe && o.depends(c.Service, r.Service))
			})
		})
	}
	for i := range resources {
		at := next(true)
		if at < 0 {
			at = max(next(false), 0) // the recipe says the opposite of the engine
		}
		resources[i] = rest[at]
		rest = slices.Delete(rest, at, at+1)
	}
	return o
}

func (o *RemovalOrder) depends(service, on string) bool {
	svc := o.services[service]
	return svc != nil && slices.Contains(svc.DependsOn, on)
}

// KeepPrerequisites protects even transitive prerequisites after a failed
// capture, stop or removal. Independent branches can still be cleaned up.
func (o *RemovalOrder) KeepPrerequisites(service string) {
	if o == nil {
		return
	}
	for _, dep := range o.prerequisites(service) {
		if !o.retained[dep] {
			o.retained[dep] = true
			o.KeepPrerequisites(dep)
		}
	}
}

// Waits says whether a container of service may be taken only once one of
// before, which comes earlier in the order, is done with: that one needs it,
// directly or not, or the recipe does not name one of the two, so nothing says
// what it needs.
func (o *RemovalOrder) Waits(service, before string) bool {
	if o == nil {
		return false
	}
	if o.services != nil && (o.services[service] == nil || o.services[before] == nil) {
		return true
	}
	seen := map[string]bool{}
	var needs func(string) bool
	needs = func(from string) bool {
		return slices.ContainsFunc(o.prerequisites(from), func(dep string) bool {
			if dep == service {
				return true
			}
			if seen[dep] {
				return false
			}
			seen[dep] = true
			return needs(dep)
		})
	}
	return needs(before)
}

// prerequisites are the services that one needs while it runs.
func (o *RemovalOrder) prerequisites(service string) []string {
	deps := o.owners[service]
	if svc := o.services[service]; svc != nil {
		deps = slices.Concat(deps, svc.DependsOn)
	}
	return deps
}

func (o *RemovalOrder) Check(service string) error {
	if o != nil && o.retained[service] {
		return fmt.Errorf("retaining prerequisite %q: dependent cleanup did not complete", service)
	}
	return nil
}
