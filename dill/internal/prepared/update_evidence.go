package prepared

import (
	"errors"
	"sort"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/preflight"
)

var ErrEvidence = errors.New("prepared update lacks exact qualified evidence")

// ContainerEvidence and ImageEvidence are private adapter facts. A future
// caller must obtain them on the same qualified engine session as the preview;
// never decode them from an HTTP request or from a prior Brine observation.
// MountFree includes image-declared volumes, not just explicit source mounts.
type ContainerEvidence struct {
	ID        string
	MountFree bool
}

type ImageEvidence struct {
	Reference string
	ID        string // sha256:<64 hex>, from an exact repository digest lookup
	MountFree bool
}

// BoundUpdate is a detached projection of one qualified read. It does not
// allocate a candidate, grant approval, or replace fresh locked comparison.
type BoundUpdate struct {
	Target          preflight.Target `json:"target"`
	Stack           string           `json:"stack"`
	InputDigest     string           `json:"inputDigest"`
	SelectionDigest string           `json:"selectionDigest"`
	NetworkID       string           `json:"networkId"`
	Replacements    []Replacement    `json:"replacements"`
}

type Replacement struct {
	Service       string `json:"service"`
	ContainerName string `json:"containerName"`
	OldID         string `json:"oldId"`
	Image         string `json:"image"`
	ImageID       string `json:"imageId"`
}

// BindUpdate requires a complete owned stack and exact recreate actions. The
// first slice rejects mixed/no-op/ensure/create plans rather than widening a
// prepared update to actions this execution record cannot express.
func BindUpdate(input UpdateInput, preview preflight.Result, owned operation.ManagedExpectation, containers []ContainerEvidence, images []ImageEvidence) (BoundUpdate, error) {
	count := len(input.Services)
	if count == 0 || count > maxServices || len(containers) != count || len(images) == 0 || len(images) > count ||
		preview.Stack != input.Stack || preview.Operation != "up" || preview.Outcome != "succeeded" || len(preview.Resources) != count+1 ||
		preview.Validate(0) != nil || owned.Mode != "update" || len(owned.Resources) != count+1 || !owned.Matches(preview.Resources) {
		return BoundUpdate{}, ErrEvidence
	}
	mountFree := make(map[string]bool, count)
	for _, c := range containers {
		if !preflight.ValidID(c.ID) || !c.MountFree || mountFree[c.ID] {
			return BoundUpdate{}, ErrEvidence
		}
		mountFree[c.ID] = true
	}
	imageIDs := make(map[string]string, len(images))
	for _, image := range images {
		if !canonicalDigestImage(image.Reference) || !preflight.ValidDigest(image.ID) || !image.MountFree || imageIDs[image.Reference] != "" {
			return BoundUpdate{}, ErrEvidence
		}
		imageIDs[image.Reference] = image.ID
	}
	out := BoundUpdate{Target: *preview.Target, Stack: input.Stack, InputDigest: *preview.InputDigest, SelectionDigest: *preview.SelectionDigest, Replacements: make([]Replacement, 0, count)}
	resources := make(map[string]string, count)
	for _, r := range preview.Resources {
		switch {
		case r.Kind == "network" && r.Presence == "present":
			out.NetworkID = r.Identity
		case r.Kind == "container" && r.Presence == "present" && r.Action == "recreate" && mountFree[r.Identity]:
			resources[r.Name] = r.Identity
		default:
			return BoundUpdate{}, ErrEvidence
		}
	}
	usedImages := make(map[string]bool, len(images))
	for _, s := range input.Services {
		oldID, imageID := resources[s.ContainerName], imageIDs[s.Image]
		if !preflight.ValidName(s.Name) || s.ContainerName != (&config.Service{}).EffectiveContainerName(input.Stack, s.Name) || oldID == "" || imageID == "" {
			return BoundUpdate{}, ErrEvidence
		}
		out.Replacements = append(out.Replacements, Replacement{s.Name, s.ContainerName, oldID, s.Image, imageID})
		delete(resources, s.ContainerName)
		usedImages[s.Image] = true
	}
	if len(resources) != 0 || len(usedImages) != len(images) || out.NetworkID == "" {
		return BoundUpdate{}, ErrEvidence
	}
	sort.Slice(out.Replacements, func(i, j int) bool { return out.Replacements[i].Service < out.Replacements[j].Service })
	return out, nil
}
