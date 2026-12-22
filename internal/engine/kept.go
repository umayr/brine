package engine

import (
	"slices"
	"strings"
)

// Dill tags the images it keeps under these prefixes: those it replaced, for
// going back to an earlier version, and those saved data was run with, without
// which a snapshot cannot be restored. Brine removes one only when the caller
// says it means to.
const (
	keptImagePrefix     = "localhost/dill-kept/"
	snapshotImagePrefix = "localhost/dill-snapshot/"
)

func taggedUnder(tags []string, prefix string) bool {
	return slices.ContainsFunc(tags, func(tag string) bool { return strings.HasPrefix(tag, prefix) })
}

// KeptLabel says what an image with these tags is kept for, or "" for one that
// is not kept.
func KeptLabel(tags []string) string {
	back, snapshot := taggedUnder(tags, keptImagePrefix), taggedUnder(tags, snapshotImagePrefix)
	switch {
	case back && snapshot:
		return "Kept for going back and for a snapshot"
	case back:
		return "Kept for going back"
	case snapshot:
		return "Kept for a snapshot"
	}
	return ""
}

// RemovesKept says what removing ref would take away, as KeptLabel does, or ""
// when nothing kept: ref is a kept tag, or the ID, whole or shortened, of an
// image that has one. Removing another tag of a kept image leaves it kept.
func RemovesKept(images []ImageInfo, ref string) string {
	if label := KeptLabel([]string{ref}); label != "" {
		return label
	}
	id := strings.TrimPrefix(ref, "sha256:")
	if id == "" {
		return ""
	}
	for _, image := range images {
		if label := KeptLabel(image.Tags); label != "" && strings.HasPrefix(strings.TrimPrefix(image.FullID, "sha256:"), id) {
			return label
		}
	}
	return ""
}

// KeptRefusal says why a kept image, by its label, was not removed.
func KeptRefusal(label string) string {
	switch label {
	case "Kept for a snapshot":
		return "This image is kept so that saved data can be restored: without it that snapshot cannot be."
	case "Kept for going back":
		return "This image is kept so that an earlier version can be deployed again."
	}
	return "This image is kept so that an earlier version can be deployed again and saved data restored."
}
