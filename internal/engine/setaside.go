package engine

import "strings"

// Dill's update with rollback renames each container it replaces, and keeps it
// until every service is ready. These are the endings it gives: one for a
// container that was running and one for a container that was not.
var setAsideSuffixes = []string{".dill-previous", ".dill-previous-stopped"}

// SetAside reports whether c is a container an update set aside. It is not a
// stray: a recover can put it back, so Brine never removes it or its image.
func SetAside(c ContainerInfo) bool {
	if c.Stack == "" {
		return false
	}
	for _, suffix := range setAsideSuffixes {
		if strings.HasSuffix(c.Name, suffix) {
			return true
		}
	}
	return false
}

// takenOverSuffix is the ending Dill gives a container it did not make and keeps
// after a take-over, to go back to by hand.
const takenOverSuffix = ".dill-taken-over"

// SetAsideUses reports whether a set-aside or taken over container was made from
// the image, named by its ID, whole or shortened, or by a reference.
func SetAsideUses(containers []ContainerInfo, image string) bool {
	id := strings.TrimPrefix(image, "sha256:")
	for _, c := range containers {
		if !SetAside(c) && !strings.HasSuffix(c.Name, takenOverSuffix) {
			continue
		}
		used := strings.TrimPrefix(c.ImageID, "sha256:")
		// A set-aside container whose image ID was not reported may use any.
		if used == "" || c.Image == image || (len(id) >= 12 && strings.HasPrefix(used, id)) {
			return true
		}
	}
	return false
}
