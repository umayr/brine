package engine

import (
	"slices"
	"strings"
)

// Dill tags the images it keeps for going back to an earlier version under
// this prefix. Brine removes one only when the caller says it means to.
const keptImagePrefix = "localhost/dill-kept/"

// KeptTags reports whether an image with these tags is kept for going back.
func KeptTags(tags []string) bool {
	return slices.ContainsFunc(tags, func(tag string) bool { return strings.HasPrefix(tag, keptImagePrefix) })
}

// RemovesKept reports whether removing ref would remove a kept tag: ref is one,
// or is the ID, whole or shortened, of an image that has one. Removing another
// tag of a kept image leaves it kept.
func RemovesKept(images []ImageInfo, ref string) bool {
	if strings.HasPrefix(ref, keptImagePrefix) {
		return true
	}
	id := strings.TrimPrefix(ref, "sha256:")
	return id != "" && slices.ContainsFunc(images, func(image ImageInfo) bool {
		return strings.HasPrefix(strings.TrimPrefix(image.FullID, "sha256:"), id) && KeptTags(image.Tags)
	})
}
