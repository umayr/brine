package plan

import (
	"fmt"
	"sort"

	"github.com/umayr/brine/dill/internal/config"
)

// PropagateReplacements adds policy-driven dependent actions to a plan. Work is
// applied to a copy so a rejected partial selection cannot alter the input.
func PropagateReplacements(p *Plan, services map[string]*config.Service, selected map[string]bool) error {
	if p == nil {
		return fmt.Errorf("nil plan")
	}
	changes := append([]Change(nil), p.Changes...)
	indices := make(map[string]int, len(changes))
	for i := range changes {
		if changes[i].Kind != KindRemove {
			indices[changes[i].Service] = i
		} // Orphans carry container names, not service keys.
	}
	// Queue semantic replacement events, not actions: restart actions do not
	// themselves trigger another propagation wave.
	queue := make([]string, 0)
	for i := range changes {
		if (selected == nil || selected[changes[i].Service]) && changes[i].Kind == KindRecreate {
			queue = append(queue, changes[i].Service)
		}
	}
	sort.Strings(queue)
	seen := map[string]bool{}
	for len(queue) > 0 {
		owner := queue[0]
		queue = queue[1:]
		if seen[owner] {
			continue
		}
		seen[owner] = true
		consumers := make([]string, 0, len(services))
		for name := range services {
			consumers = append(consumers, name)
		}
		sort.Strings(consumers)
		for _, name := range consumers {
			svc := services[name]
			if svc == nil {
				continue
			}
			depends := false
			for _, dep := range svc.DependsOn {
				if dep == owner {
					depends = true
					break
				}
			}
			if !depends {
				continue
			}
			policy := svc.Policies[owner].OnReplace
			if policy == "" || policy == "none" {
				continue
			}
			idx, exists := indices[name]
			if !exists { // absent from the plan means not an existing affected container
				continue
			}
			if selected != nil && !selected[name] && changes[idx].Kind != KindCreate {
				return fmt.Errorf("replacement of %q affects unselected service %q", owner, name)
			}
			if policy == "restart" {
				if changes[idx].Kind == KindNoop {
					changes[idx].Kind = KindRestart
					changes[idx].Diffs = append(changes[idx].Diffs, FieldDiff{Field: "reason", Before: "", After: "dependency " + owner + " replacement"})
				}
				continue
			}
			if policy != "recreate" {
				return fmt.Errorf("invalid onReplace policy %q for %q", policy, name)
			}
			if changes[idx].Kind == KindCreate || changes[idx].Kind == KindRecreate {
				continue
			}
			changes[idx].Kind = KindRecreate
			changes[idx].Diffs = append(changes[idx].Diffs, FieldDiff{Field: "reason", Before: "", After: "dependency " + owner + " replacement"})
			queue = append(queue, name)
			sort.Strings(queue)
		}
	}
	p.Changes = changes
	return nil
}
