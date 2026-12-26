package updates

import "github.com/umayr/brine/internal/settingsfile"

// Fix has what the settings file names read in place of what is saved, which
// stays as it is. Call it before Run.
func (c *Checker) Fix(file settingsfile.Updates) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.file = file
}
