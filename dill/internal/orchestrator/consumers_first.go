package orchestrator

import (
	"slices"
	"strings"
)

// sharedNetwork is the ID or name of the container whose network live shares,
// or empty if it has its own.
func sharedNetwork(live *LiveConfig) string {
	if live == nil {
		return ""
	}
	ref, _ := strings.CutPrefix(live.NetworkMode, "container:")
	if ref == live.NetworkMode {
		return ""
	}
	return ref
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
			owner, ok := byRef[sharedNetwork(lives[id])]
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
