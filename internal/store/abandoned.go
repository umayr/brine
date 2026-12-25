package store

import (
	"log"
	"os"
	"path/filepath"
	"regexp"
)

// staging says, for each folder in the data folder, what os.MkdirTemp calls the
// folders that a stack, the recipe library or a catalog is made in.
var staging = map[string]*regexp.Regexp{
	"":         regexp.MustCompile(`^\.(stack-new|recipes-attempt)-[0-9]+$`),
	"stacks":   regexp.MustCompile(`^\.git-attempt-[0-9]+$`),
	"catalogs": regexp.MustCompile(`^\.new-[0-9]+$`),
}

// RemoveAbandoned removes the folders of that kind that a crash left: a whole
// clone, or a copy of a stack's files. The caller holds the data folder's lock
// and has started nothing yet, so none is in use.
func (s *FSStore) RemoveAbandoned() {
	for folder, name := range staging {
		parent := filepath.Join(s.dataDir, folder)
		entries, err := os.ReadDir(parent)
		if err != nil {
			continue // whoever needs the folder says so
		}
		for _, e := range entries {
			if !e.IsDir() || !name.MatchString(e.Name()) {
				continue
			}
			path := filepath.Join(parent, e.Name())
			if err := os.RemoveAll(path); err != nil {
				log.Printf("%s was left by a Brine that was cut off and cannot be removed: %v", path, err)
			}
		}
	}
}
