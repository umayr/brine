package hostdeploy

import (
	"errors"
	"path/filepath"
	"slices"

	"github.com/umayr/brine/internal/ownerfile"
)

// FileSettingsFile holds, in the data directory, whether stacks' data can be
// looked into. Backups leave it out, so a restored Brine has it off.
const FileSettingsFile = "files.json"

// DefaultFileLimit is the largest download until an owner sets another.
const DefaultFileLimit = 1 << 30

// FileSettings say whether an owner can look into the data of stacks, on which
// hosts, and how much one download holds.
type FileSettings struct {
	On       bool
	MaxBytes uint64
	Hosts    []string
}

// Allows reports whether the data of stacks on a host can be looked into.
func (s FileSettings) Allows(host string) bool { return s.On && slices.Contains(s.Hosts, host) }

// ErrFileSettings is a file that is there and cannot be used.
var ErrFileSettings = NewNotSent("", "files.json is damaged or unreadable, so no stack's data can be opened")

// FileSettingsStore reads the file each time it is asked, so that removing it
// closes everything at once.
type FileSettingsStore struct{ Dir string }

type fileSettingsDocument struct {
	Version  int      `json:"version"`
	On       bool     `json:"on"`
	MaxBytes uint64   `json:"max_bytes"`
	Hosts    []string `json:"hosts"`
}

// Load reads the settings. Those it gives with an error allow nothing.
func (s FileSettingsStore) Load() (FileSettings, error) {
	var doc fileSettingsDocument
	found, err := ownerfile.ReadDocument(filepath.Join(s.Dir, FileSettingsFile), &doc)
	if err == nil && !found {
		return FileSettings{MaxBytes: DefaultFileLimit}, nil
	}
	if err != nil || doc.Version != 1 || doc.MaxBytes == 0 {
		return FileSettings{MaxBytes: DefaultFileLimit}, ErrFileSettings
	}
	return FileSettings{On: doc.On, MaxBytes: doc.MaxBytes, Hosts: doc.Hosts}, nil
}

// Save writes the settings. Only the page in Settings calls it, for an owner in
// a browser session.
func (s FileSettingsStore) Save(in FileSettings) error {
	if ownerfile.WriteDocument(filepath.Join(s.Dir, FileSettingsFile), fileSettingsDocument{1, in.On, in.MaxBytes, in.Hosts}) != nil {
		return errors.New("files.json could not be saved, so nothing changed")
	}
	return nil
}
