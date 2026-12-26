package git

import (
	"strings"

	"github.com/umayr/brine/internal/settingsfile"
)

// over is s with what the settings file names in its place.
func over(s Settings, file settingsfile.Git) Settings {
	if file.PollInterval != nil {
		// As a person types it: 10m rather than 10m0s.
		every := file.PollInterval.Duration().String()
		if strings.HasSuffix(every, "m0s") {
			every = strings.TrimSuffix(every, "0s")
		}
		if strings.HasSuffix(every, "h0m") {
			every = strings.TrimSuffix(every, "0m")
		}
		s.PollInterval = every
	}
	s.Submodules = settingsfile.Or(file.Submodules, s.Submodules)
	s.SubmoduleHosts = settingsfile.Or(file.SubmoduleHosts, s.SubmoduleHosts)
	return s
}

// keepSaved is s with the saved value wherever the file names one, which is
// never written over the saved one.
func keepSaved(s, saved Settings, file settingsfile.Git) Settings {
	if file.PollInterval != nil {
		s.PollInterval = saved.PollInterval
	}
	if file.Submodules != nil {
		s.Submodules = saved.Submodules
	}
	if file.SubmoduleHosts != nil {
		s.SubmoduleHosts = saved.SubmoduleHosts
	}
	return s
}

// Fix has what the settings file names read in place of what is saved. It
// refuses what Save would.
func (f *SettingsFile) Fix(file settingsfile.Git) error {
	checked, err := check(over(Settings{}, file))
	if err != nil {
		return err
	}
	if file.SubmoduleHosts != nil {
		file.SubmoduleHosts = &checked.SubmoduleHosts
	}
	f.file = file
	return nil
}
