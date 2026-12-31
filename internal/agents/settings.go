package agents

import (
	"errors"
	"path/filepath"
	"slices"

	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/settingsfile"
)

// SettingsFile is the MCP server's settings in the data directory. Backups
// leave it out, so a restored Brine has the server off.
const SettingsFile = "agents.json"

// Settings say whether the MCP server answers, and with which tools.
type Settings struct {
	On    bool
	Tools []string // names of those switched on, sorted
}

// Has reports whether a tool is switched on.
func (s Settings) Has(tool string) bool { return slices.Contains(s.Tools, tool) }

// defaultSettings are those of a Brine that has no file.
func defaultSettings() Settings { return Settings{Tools: []string{ToolGuide, ToolListStacks}} }

// ErrSettings is a file that is there and cannot be used. The server is off.
var ErrSettings = errors.New("agents.json is damaged or unreadable, so the MCP server is off")

// SettingsStore reads the file each time it is asked, so that removing it turns
// the server off at once.
type SettingsStore struct {
	Dir  string
	File settingsfile.Agents // read in place of what is saved
}

type settingsDocument struct {
	Version int      `json:"version"`
	On      bool     `json:"on"`
	Tools   []string `json:"tools"`
}

// Load reads the settings. Whatever it does not understand is an error, and the
// settings it gives with one are off and have no tool.
func (s SettingsStore) Load() (Settings, error) {
	saved, err := s.saved()
	if err != nil {
		return saved, err
	}
	return over(saved, s.File), nil
}

func (s SettingsStore) saved() (Settings, error) {
	var doc settingsDocument
	found, err := ownerfile.ReadDocument(filepath.Join(s.Dir, SettingsFile), &doc)
	if err == nil && !found {
		return defaultSettings(), nil
	}
	if err != nil || doc.Version != 1 || !KnownTools(doc.Tools) {
		return Settings{}, ErrSettings
	}
	return Settings{On: doc.On, Tools: doc.Tools}, nil
}

// KnownTools says whether each name is a tool's, and none is there twice.
func KnownTools(names []string) bool {
	seen := map[string]bool{}
	for _, name := range names {
		if toolNamed(name) == nil || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}

// Save writes the settings. Only the page in Settings calls it, for an owner in
// a browser session.
func (s SettingsStore) Save(in Settings) error {
	tools := slices.Clone(in.Tools)
	slices.Sort(tools)
	if !KnownTools(tools) {
		return errors.New("there is no such tool")
	}
	// What the file names is never written over what is saved.
	saved, err := s.saved()
	if err != nil {
		saved = defaultSettings()
	}
	if s.File.Enabled != nil {
		in.On = saved.On
	}
	if s.File.Tools != nil {
		tools = saved.Tools
	}
	if ownerfile.WriteDocument(filepath.Join(s.Dir, SettingsFile), settingsDocument{1, in.On, tools}) != nil {
		return errors.New("agents.json could not be saved, so nothing changed")
	}
	return nil
}
