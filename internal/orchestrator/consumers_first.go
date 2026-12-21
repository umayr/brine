package orchestrator

import (
	"slices"
	"strings"
)

// SharedNetwork is the ID or name of the container whose network live shares,
// or empty if it has its own.
func SharedNetwork(live *LiveConfig) string {
	if live == nil {
		return ""
	}
	ref, _ := strings.CutPrefix(live.NetworkMode, "container:")
	if ref == live.NetworkMode {
		return ""
	}
	return ref
}

// ConsumersFirst moves a container that shares the network of another one in
// front of it, and keeps the order otherwise. shared maps a container ID to
// what SharedNetwork says of it. It is for a removal that has no recipe to order
// it: an engine can refuse to remove an owner that still has consumers.
func ConsumersFirst(resources []OwnedResource, shared map[string]string) {
	byRef := map[string]string{}
	for _, r := range resources {
		byRef[r.ID], byRef[r.Name] = r.ID, r.ID
	}
	depth := func(id string) int {
		seen := map[string]bool{}
		n := 0
		for !seen[id] {
			seen[id] = true
			owner, ok := byRef[shared[id]]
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
