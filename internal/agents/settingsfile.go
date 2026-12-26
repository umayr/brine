package agents

import (
	"errors"
	"slices"

	"github.com/umayr/brine/internal/settingsfile"
)

// CheckFile refuses tools of the settings file that there are none of.
func CheckFile(file settingsfile.Agents) error {
	if file.Tools != nil && !knownTools(*file.Tools) {
		return errors.New("tools names one that there is none of, or one twice")
	}
	return nil
}

// over is s with what the settings file names in its place.
func over(s Settings, file settingsfile.Agents) Settings {
	s.On = settingsfile.Or(file.Enabled, s.On)
	if file.Tools != nil {
		s.Tools = slices.Sorted(slices.Values(*file.Tools))
	}
	return s
}

// DefaultTools are those on where nothing is saved.
func DefaultTools() []string { return slices.Sorted(slices.Values(defaultSettings().Tools)) }
