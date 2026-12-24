package agents

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// SettingsFile is the MCP server's settings in the data directory. Backups
// leave it out, so a restored Brine has the server off.
const SettingsFile = "agents.json"

const maxSettings = 16 << 10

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
type SettingsStore struct{ Dir string }

type settingsDocument struct {
	Version int      `json:"version"`
	On      bool     `json:"on"`
	Tools   []string `json:"tools"`
}

// Load reads the settings. Whatever it does not understand is an error, and the
// settings it gives with one are off and have no tool.
func (s SettingsStore) Load() (Settings, error) {
	fd, err := unix.Open(filepath.Join(s.Dir, SettingsFile), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return defaultSettings(), nil
	}
	if err != nil {
		return Settings{}, ErrSettings
	}
	f := os.NewFile(uintptr(fd), SettingsFile)
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || info.Size() > maxSettings {
		return Settings{}, ErrSettings
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSettings))
	if err != nil {
		return Settings{}, ErrSettings
	}
	var doc settingsDocument
	d := json.NewDecoder(strings.NewReader(string(data)))
	d.DisallowUnknownFields()
	if d.Decode(&doc) != nil || d.Decode(new(any)) != io.EOF || doc.Version != 1 || !knownTools(doc.Tools) {
		return Settings{}, ErrSettings
	}
	return Settings{On: doc.On, Tools: doc.Tools}, nil
}

func knownTools(names []string) bool {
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
	if !knownTools(tools) {
		return errors.New("there is no such tool")
	}
	data, err := json.MarshalIndent(settingsDocument{1, in.On, tools}, "", "  ")
	if err != nil {
		return err
	}
	failed := errors.New("agents.json could not be saved, so nothing changed")
	f, err := os.CreateTemp(s.Dir, ".agents-*") // 0600
	if err != nil {
		return failed
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(data, '\n'))
	if errors.Join(err, f.Sync(), f.Close()) != nil || os.Rename(f.Name(), filepath.Join(s.Dir, SettingsFile)) != nil {
		return failed
	}
	if dir, err := os.Open(s.Dir); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}
