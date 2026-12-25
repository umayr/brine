package store

import (
	"log"
	"os"
	"path/filepath"
	"regexp"
)

// stagingName is a folder that a stack or the recipe library is made in, with
// the number os.MkdirTemp gives it. No stack can have such a name.
var stagingName = regexp.MustCompile(`^\.(git-attempt|stack-new|recipes-attempt)-[0-9]+$`)

// RemoveAbandoned removes the folders of that kind that a crash left: a whole
// clone, or a copy of a stack's files. The caller holds the data folder's lock
// and has started nothing yet, so none is in use.
func (s *FSStore) RemoveAbandoned() {
	for _, parent := range []string{s.dataDir, filepath.Join(s.dataDir, "stacks")} {
		entries, err := os.ReadDir(parent)
		if err != nil {
			continue // whoever needs the folder says so
		}
		for _, e := range entries {
			if !e.IsDir() || !stagingName.MatchString(e.Name()) {
				continue
			}
			path := filepath.Join(parent, e.Name())
			if err := os.RemoveAll(path); err != nil {
				log.Printf("%s was left by a Brine that was cut off and cannot be removed: %v", path, err)
			}
		}
	}
}
