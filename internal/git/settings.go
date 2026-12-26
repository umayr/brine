package git

import (
	"cmp"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/gitcred"
	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/settingsfile"
)

const (
	// DefaultPoll and MinimumPoll bound how often a repository is fetched.
	DefaultPoll = 5 * time.Minute
	MinimumPoll = time.Minute

	// SettingsName is the settings' file in the data directory.
	SettingsName = "git-settings.json"

	maxSubmoduleHosts = 100
)

// CheckInterval refuses a poll interval that is not one. Empty is the default.
func CheckInterval(v string) error {
	if v = strings.TrimSpace(v); v == "" {
		return nil
	}
	if d, err := time.ParseDuration(v); err != nil || d < MinimumPoll {
		return errors.New("use a duration of at least 1m, such as 5m")
	}
	return nil
}

// Settings are the owner's defaults for new repositories and Git stacks, and the
// hosts that submodules may come from beside the repository's own.
type Settings struct {
	PollInterval   string   `json:"poll_interval,omitempty"`
	Submodules     bool     `json:"submodules,omitempty"`
	SubmoduleHosts []string `json:"submodule_hosts,omitempty"`
}

// SettingsFile keeps Settings in a data directory.
type SettingsFile struct {
	path string
	file settingsfile.Git // read in place of what is saved
}

// OpenSettings returns the settings of dataDir. Nothing is created until a save.
func OpenSettings(dataDir string) *SettingsFile {
	return &SettingsFile{path: filepath.Join(dataDir, SettingsName)}
}

// Read is the zero Settings before the first save. A file that cannot be read is
// an error, never the defaults.
func (f *SettingsFile) Read() (Settings, error) {
	if f == nil {
		return Settings{}, nil
	}
	s, err := f.saved()
	if err != nil {
		return Settings{}, err
	}
	return over(s, f.file), nil
}

func (f *SettingsFile) saved() (Settings, error) {
	list, err := ownerfile.Read[Settings](f.path)
	if err != nil || len(list) > 1 {
		return Settings{}, errors.New("the Git settings cannot be read")
	}
	if len(list) == 0 {
		return Settings{}, nil
	}
	return list[0], nil
}

// Save checks and keeps s. Its hosts are as they were typed.
func (f *SettingsFile) Save(s Settings) error {
	saved, _ := f.saved() // what cannot be read is replaced
	s, err := check(keepSaved(s, saved, f.file))
	if err != nil {
		return err
	}
	if ownerfile.Write(f.path, []Settings{s}) != nil {
		return errors.New("the Git settings could not be saved")
	}
	return nil
}

func check(s Settings) (Settings, error) {
	s.PollInterval = strings.TrimSpace(s.PollInterval)
	if err := CheckInterval(s.PollInterval); err != nil {
		return s, err
	}
	var hosts []string
	for _, typed := range s.SubmoduleHosts {
		// As credentials name it, without the usual port of either kind.
		host, err := gitcred.Host(typed, gitcred.SSH)
		if err == nil {
			host, err = gitcred.Host(host, gitcred.HTTPS)
		}
		if err != nil {
			return s, err
		}
		if !slices.Contains(hosts, host) {
			hosts = append(hosts, host)
		}
	}
	if len(hosts) > maxSubmoduleHosts {
		return s, errors.New("too many hosts")
	}
	s.SubmoduleHosts = hosts
	return s, nil
}

// New is how often a new repository or Git stack is fetched, and whether with its
// submodules: as asked for, or as the settings say.
func (f *SettingsFile) New(interval string, submodules *bool) (string, bool, error) {
	s, err := f.Read()
	if err != nil {
		return "", false, err
	}
	if submodules != nil {
		s.Submodules = *submodules
	}
	return cmp.Or(strings.TrimSpace(interval), s.PollInterval), s.Submodules, nil
}
