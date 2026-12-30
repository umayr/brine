package jobclock

import (
	"errors"
	"log"
	"sync"

	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/settingsfile"
)

// ZoneFile is the name, in the data folder, of the file with the time zone an
// owner set.
const ZoneFile = "time-zone.json"

// From is where the time zone that counts comes from.
type From string

const (
	// FromFile is what the settings file names.
	FromFile From = "file"
	// FromSettings is what an owner set.
	FromSettings From = "set"
	// FromContainer is the TZ variable of Brine's own process.
	FromContainer From = "container"
	// FromNone is UTC, for want of both.
	FromNone From = "none"
)

var (
	// ErrZone refuses a name that is no time zone.
	ErrZone = errZone
	// ErrZoneUnread is a saved time zone that cannot be read.
	ErrZoneUnread = errors.New("the saved time zone cannot be read, so no schedule without a zone runs; save it again in Settings")
	errZoneSave   = errors.New("the time zone could not be saved, so nothing changed")
)

type zoneDocument struct {
	Version int    `json:"version"`
	Zone    string `json:"zone"`
}

// Setting is the time zone of a schedule that names none: what the settings file
// names, else what an owner set, else TZ where it is a known zone, else UTC.
type Setting struct {
	path      string // empty: in memory only
	container string // TZ, "" where it counts as none

	mu     sync.Mutex
	file   string
	set    string
	broken bool
}

// OpenZone reads the setting saved at path. tz is the TZ variable of Brine's own
// process and isSet whether there is one. One that is no known zone is logged.
func OpenZone(path, tz string, isSet bool) *Setting {
	s := &Setting{path: path}
	if isSet {
		if _, err := Zone(tz); err != nil {
			log.Printf("TZ is %q, which is not a time zone Brine knows, so it counts as none", tz)
		} else {
			s.container = tz
		}
	}
	if path == "" {
		return s
	}
	var doc zoneDocument
	found, err := ownerfile.ReadDocument(path, &doc)
	if found && err == nil && doc.Zone != "" {
		_, err = Zone(doc.Zone)
	}
	if err != nil || found && doc.Version != 1 {
		s.broken = true
		log.Printf("%s: %v", path, ErrZoneUnread)
		return s
	}
	s.set = doc.Zone
	return s
}

// Zone is the name of the zone that counts, and where it comes from. Where the
// saved one cannot be read, none counts.
func (s *Setting) Zone() (string, From, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.file != "":
		return s.file, FromFile, nil
	case s.broken:
		return "", "", ErrZoneUnread
	case s.set != "":
		return s.set, FromSettings, nil
	case s.container != "":
		return s.container, FromContainer, nil
	}
	return "UTC", FromNone, nil
}

// Fix has the zone that the settings file names count before what is saved, which
// stays as it is.
func (s *Setting) Fix(name string) error {
	if _, err := Zone(name); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.file = name
	return nil
}

// Set saves the zone an owner chose.
func (s *Setting) Set(name string) error {
	if _, err := Zone(name); err != nil {
		return err
	}
	return s.save(name)
}

// Clear forgets the owner's choice.
func (s *Setting) Clear() error { return s.save("") }

func (s *Setting) save(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file != "" {
		return settingsfile.ErrSet
	}
	if s.path != "" && ownerfile.WriteDocument(s.path, zoneDocument{1, name}) != nil {
		return errZoneSave
	}
	s.set, s.broken = name, false
	return nil
}
