package orchestrator

import (
	"context"
	"encoding/hex"
	"strings"
)

// The image of a saved snapshot is held by a tag of its own, apart from those
// of replaced images, so that nothing which trims or prunes those counts it.
const snapshotRoot = "localhost/dill-snapshot/"

// SnapshotImageRepository holds the images of one service's snapshots. Each tag
// in it is a snapshot's ID.
func SnapshotImageRepository(stack, service string) string {
	return snapshotRoot + keptPart(stack) + "/" + keptPart(service)
}

// SnapshotImage is the tag of one snapshot.
type SnapshotImage struct {
	Ref string
	ID  string // the snapshot's
}

// SnapshotImages lists the snapshot tags of a stack. A tag that does not read
// as one of Dill's is not Dill's to touch.
func SnapshotImages(ctx context.Context, keeper ImageKeeper, stack string) ([]SnapshotImage, error) {
	all, err := keeper.TaggedImages(ctx)
	if err != nil {
		return nil, err
	}
	prefix := snapshotRoot + keptPart(stack) + "/"
	var out []SnapshotImage
	for _, image := range all {
		rest, ours := strings.CutPrefix(image.Ref, prefix)
		service, id, ok := strings.Cut(rest, ":")
		if ours && ok && isHex(service, 16) && isHex(id, 32) {
			out = append(out, SnapshotImage{Ref: image.Ref, ID: id})
		}
	}
	return out, nil
}

func isHex(s string, n int) bool {
	_, err := hex.DecodeString(s)
	return len(s) == n && err == nil
}

// HeldBySnapshot says that an image has a snapshot tag and at most one other
// name. An engine refuses to remove such an image by its ID; removing the other
// name alone, forced so that an image a container uses is left as it is,
// untags it and keeps what the snapshot needs.
func HeldBySnapshot(ctx context.Context, keeper ImageKeeper, id string) (bool, error) {
	all, err := keeper.TaggedImages(ctx)
	if err != nil {
		return false, err
	}
	id = strings.TrimPrefix(id, "sha256:")
	held, others := false, 0
	for _, image := range all {
		switch {
		case strings.TrimPrefix(image.ID, "sha256:") != id:
		case strings.HasPrefix(image.Ref, snapshotRoot):
			held = true
		default:
			others++
		}
	}
	return held && others <= 1, nil
}
