package plan

import (
	"slices"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// podmanCapDiff restates a Podman container's capability sets in the terms of
// capAdd and capDrop, so that they compare like Docker's. Each result equals the
// declared value when the container holds what the request amounts to,
// (default - capDrop) + capAdd, and otherwise describes the container. A
// declared drop of a capability that is not a default changes neither side, so
// only config_hash shows it being added or removed.
func podmanCapDiff(svc *config.Service, sets *orchestrator.CapabilitySets) (capAdd, capDrop []string) {
	capAdd, capDrop = svc.CapAdd, svc.NormalizedCapDrop()
	want := slices.Clone(svc.CapAdd)
	if !slices.Contains(capDrop, config.CapDropAll) {
		for _, c := range sets.Default {
			if !slices.Contains(capDrop, c) {
				want = append(want, c)
			}
		}
	}
	var addDiffers, dropDiffers bool
	for _, c := range sets.Bounding {
		if !slices.Contains(want, c) { // should not be there
			if slices.Contains(sets.Default, c) {
				dropDiffers = true
			} else {
				addDiffers = true
			}
		}
	}
	for _, c := range want {
		if !slices.Contains(sets.Bounding, c) { // should be there
			if slices.Contains(svc.CapAdd, c) {
				addDiffers = true
			} else {
				dropDiffers = true
			}
		}
	}
	if addDiffers {
		capAdd = nil
		for _, c := range sets.Bounding {
			if slices.Contains(svc.CapAdd, c) || !slices.Contains(sets.Default, c) {
				capAdd = append(capAdd, c)
			}
		}
	}
	if dropDiffers {
		capDrop = nil
		for _, c := range sets.Default {
			if !slices.Contains(sets.Bounding, c) {
				capDrop = append(capDrop, c)
			}
		}
	}
	return capAdd, capDrop
}
