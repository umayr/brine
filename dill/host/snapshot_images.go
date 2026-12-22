package host

import (
	"context"
	"slices"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Why a save that succeeded cannot be restored.
const imageGone = "the image of this data is no longer on the engine, so this snapshot cannot be restored"

// holdImage tags the image of a save's data, so that it stays on the engine as
// long as the snapshot is saved. gone says there is no image left to tag.
func (r *snapshotRecords) holdImage(service, id, imageID string) (gone bool, err error) {
	keeper, ok := r.a.engine.(orchestrator.ImageKeeper)
	if !ok || imageID == "" {
		return false, nil
	}
	c, cancel := detached(context.Background(), changeDeadline)
	defer cancel()
	here, err := r.a.engine.LocalImageID(c, imageID)
	if err != nil || here == "" {
		return err == nil, err
	}
	return false, keeper.TagImage(c, imageID, orchestrator.SnapshotImageRepository(r.a.stack, service), id)
}

// releaseImage removes a snapshot's tag, by name and never forced. One that
// cannot be removed fails nothing: a later tidy tries again.
func releaseImage(ctx context.Context, keeper orchestrator.ImageKeeper, ref string) {
	c, cancel := detached(ctx, changeDeadline)
	defer cancel()
	_ = keeper.RemoveImage(c, ref, false)
}

// tidySnapshotImages removes the tags of the stack's snapshots whose record says
// that they expired, failed or were removed. A tag without a record stays: after the state
// folder is lost, its data may still be there and need the image. It runs under
// the stack's lock, so no save is in flight.
func (a *applyRun) tidySnapshotImages(ctx context.Context, keeper orchestrator.ImageKeeper) {
	c, cancel := detached(ctx, changeDeadline)
	tags, err := orchestrator.SnapshotImages(c, keeper, a.stack)
	cancel()
	if err != nil || len(tags) == 0 {
		return
	}
	// Records that cannot be read say nothing about what may go.
	file, err := a.h.readSnapshots(a.engineID, a.stack)
	if err != nil {
		return
	}
	keep := held(a.req.Request, file.Restores)
	var over []string
	for _, record := range file.Records {
		if slices.Contains([]SnapshotState{SnapshotFailed, SnapshotExpired, SnapshotRemoved, SnapshotRemoveFailed}, record.State) &&
			!slices.Contains(keep, record.ID) {
			over = append(over, record.ID)
		}
	}
	for _, tag := range tags {
		if slices.Contains(over, tag.ID) {
			releaseImage(ctx, keeper, tag.Ref)
		}
	}
}
