package destinations

import (
	"slices"
	"strings"

	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/settingsfile"
)

// FromFile is the destination that the settings file has under name, checked as
// a typed one is. kindOf is the kind of a connection of the secret providers.
func FromFile(name string, in settingsfile.Destination, kindOf func(connection string) (secrets.Kind, bool)) (Destination, error) {
	d := Destination{Name: name, Kind: in.Kind, Address: in.Address, Keep: in.Keep, ReadDays: in.ReadBackEvery.Days()}
	for _, variable := range append([]string{""}, settingsfile.Names(in.Variables)...) {
		ref := in.Secret
		if variable != "" {
			ref = in.Variables[variable]
		}
		c := Credential{Variable: variable, Connection: ref.Connection, Key: ref.Key, Version: ref.Version}
		if ref.Connection != "" {
			kind, ok := kindOf(ref.Connection)
			if !ok {
				return d, errNoConnection
			}
			if c.Kind = kind; kind == secrets.KindVault {
				c.Path = ref.Path
			} else {
				c.Folder = ref.Path
			}
		}
		d.Credentials = append(d.Credentials, c)
	}
	return d, d.Check()
}

// Fix has the settings file's destinations read in place of the saved ones of
// their names, which stay as they are.
func (s *Store) Fix(file []Destination) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.file = file
}

// FromSettingsFile says that the settings file has the destination of name.
func (s *Store) FromSettingsFile(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fixed(name)
}

func (s *Store) fixed(name string) bool {
	return slices.ContainsFunc(s.file, func(d Destination) bool { return d.Name == name })
}

func (s *Store) withFile(saved []Destination) []Destination {
	list := append(slices.DeleteFunc(saved, func(d Destination) bool { return s.fixed(d.Name) }), s.file...)
	slices.SortFunc(list, func(a, b Destination) int { return strings.Compare(a.Name, b.Name) })
	return list
}
