package host

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Why an image is kept.
type ImageUse string

const (
	// ImageGoBack is tagged as one a deploy replaced.
	ImageGoBack ImageUse = "go_back"
	// ImageSnapshot is needed to restore, or to save again, a service's data.
	ImageSnapshot ImageUse = "snapshot"
	// ImageNamed has another name that Dill gave it.
	ImageNamed ImageUse = "named"
	// ImageRecipe is named by the recipe of a stack.
	ImageRecipe ImageUse = "recipe"
)

// KeptImages names the images that Dill keeps, by ID without the algorithm. It
// takes no lock and holds nothing up: what it says may have changed by the time
// it is read. An error says nothing about what is kept, so nothing may be
// removed then.
//
// It does not know which images containers use: ask the engine, and remove
// without force.
func (h *Host) KeptImages(ctx context.Context) (map[string]ImageUse, error) {
	engine, err := h.connect(ctx)
	if err != nil {
		return nil, planError(ctx, err, nil)
	}
	defer engine.Close()
	keeper, ok := engine.(orchestrator.ImageKeeper)
	if !ok {
		return nil, &Error{Reason: ReasonInternal}
	}
	tags, err := keeper.TaggedImages(ctx)
	if err != nil {
		return nil, engineError(ctx, ReasonEngineUnavailable, err, nil)
	}
	kept := map[string]ImageUse{}
	keep := func(id string, why ImageUse) {
		id = strings.TrimPrefix(id, "sha256:")
		// A tag says more than a record, and going back more than any other.
		if id != "" && (kept[id] == "" || why == ImageGoBack) {
			kept[id] = why
		}
	}
	for _, image := range tags {
		if use, ours := orchestrator.DillImage(image.Ref); ours {
			why := ImageNamed
			switch use {
			case "kept":
				why = ImageGoBack
			case "snapshot":
				why = ImageSnapshot
			}
			keep(image.ID, why)
		}
	}
	files, err := h.state.AllSnapshots()
	if err != nil {
		return nil, journalError(err)
	}
	for _, data := range files {
		var file snapshotFile
		if json.Unmarshal(data, &file) != nil {
			return nil, &Error{Reason: ReasonStateUnavailable}
		}
		for _, record := range file.Records {
			if record.State == SnapshotFailed || record.State == SnapshotRemoved {
				continue
			}
			if record.ImageID == "" {
				return nil, &Error{Reason: ReasonStateUnavailable}
			}
			keep(record.ImageID, ImageSnapshot)
		}
		for _, id := range file.Images {
			keep(id, ImageSnapshot)
		}
	}
	return kept, h.keepNamed(ctx, engine, keep)
}

// HoldImages is KeptImages under the lock of the removal of one image: no Apply
// runs until release is called. It does not wait: [ReasonStackBusy] means that
// an Apply runs or waits, or another removal holds it.
func (h *Host) HoldImages(ctx context.Context) (kept map[string]ImageUse, release func(), err error) {
	release, err = h.state.HoldImages()
	if err != nil {
		return nil, nil, journalError(err)
	}
	if kept, err = h.KeptImages(ctx); err != nil {
		release()
		return nil, nil, err
	}
	return kept, release, nil
}

// HoldApplies keeps every Apply on this host from starting until release is
// called, so that what one could use can be looked at and removed. Like
// [Host.HoldImages] it does not wait: [ReasonStackBusy] means that one runs.
func (h *Host) HoldApplies() (release func(), err error) {
	if release, err = h.state.HoldImages(); err != nil {
		return nil, journalError(err)
	}
	return release, nil
}

// keepNamed keeps what every stack's note names, and errors for a stack that
// has containers and no note: its recipe may name images nobody has listed.
func (h *Host) keepNamed(ctx context.Context, engine orchestrator.Engine, keep func(string, ImageUse)) error {
	stacks, err := engine.ListStacks(ctx)
	if err != nil {
		return engineError(ctx, ReasonEngineUnavailable, err, nil)
	}
	notes, err := h.state.ImageNotes()
	if err != nil {
		return journalError(err)
	}
	noted := map[string]bool{}
	for _, note := range notes {
		noted[note.Stack] = true
		for _, ref := range slices.Concat(note.Deployed, note.Since) {
			id, err := engine.LocalImageID(orchestrator.WithPlatform(ctx, ref.Platform), ref.Reference)
			if err != nil {
				return engineError(ctx, ReasonEngineUnavailable, err, nil)
			}
			keep(id, ImageRecipe)
		}
	}
	for _, s := range stacks {
		if !noted[s.Name] {
			return &Error{Reason: ReasonImagesUnknown, Detail: s.Name}
		}
	}
	return nil
}
