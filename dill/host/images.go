package host

import (
	"context"
	"encoding/json"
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
)

// HoldImages names the images that Dill keeps, by ID without the algorithm, and
// keeps every Apply from starting until release is called, so that another image
// can be removed meanwhile. An Apply that is running is [ReasonStackBusy]. An
// error says nothing about what is kept, so nothing may be removed then.
//
// It does not know which images containers use: ask the engine, and remove
// without force.
func (h *Host) HoldImages(ctx context.Context) (kept map[string]ImageUse, release func(), err error) {
	release, err = h.state.HoldImages()
	if err != nil {
		return nil, nil, journalError(err)
	}
	if kept, err = h.keptImageIDs(ctx); err != nil {
		release()
		return nil, nil, err
	}
	return kept, release, nil
}

func (h *Host) keptImageIDs(ctx context.Context) (map[string]ImageUse, error) {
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
			if record.State != SnapshotFailed && record.State != SnapshotRemoved {
				keep(record.ImageID, ImageSnapshot)
			}
		}
		for _, id := range file.Images {
			keep(id, ImageSnapshot)
		}
	}
	return kept, nil
}
