// Package destinations keeps the named places that the restic and rclone blocks
// of a recipe (dill's restic.pkl and rclone.pkl) send copies to. A destination
// holds references to secrets, never a value or a password.
package destinations

import (
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/settingsfile"
)

// File is the store's name in the data directory.
const File = "backup-destinations.json"

const (
	Restic = "restic"
	Rclone = "rclone"
)

// The stack variables a chosen destination fills in, which the blocks read.
const (
	VarName     = "BACKUP_DESTINATION"
	VarKind     = "BACKUP_KIND"
	VarAddress  = "BACKUP_ADDRESS"
	VarKeep     = "BACKUP_KEEP"
	VarReadDays = "BACKUP_READ_DAYS"
	VarSecrets  = "BACKUP_SECRETS"
)

// Variables are all of them.
var Variables = []string{VarName, VarKind, VarAddress, VarKeep, VarReadDays, VarSecrets}

var ErrUnreadable = errors.New("the backup destinations cannot be read")

var errNoConnection = errors.New("there is no secret provider connection of this name")

// Credential is one secret the block asks for: the program's own password or
// settings file, when Variable is empty, or one given to it as the environment
// variable Variable. With no Connection each stack types the value.
type Credential struct {
	Variable   string       `json:"variable,omitempty"`
	Connection string       `json:"connection,omitempty"`
	Kind       secrets.Kind `json:"kind,omitempty"`
	Path       string       `json:"path,omitempty"`   // Vault
	Folder     string       `json:"folder,omitempty"` // Infisical
	Key        string       `json:"key,omitempty"`
	Version    uint64       `json:"version,omitempty"`
}

// Binding is the credential's secret binding, or nil when the value is typed.
func (c Credential) Binding() *secretfiles.Binding {
	if c.Connection == "" {
		return nil
	}
	return &secretfiles.Binding{Connection: c.Connection, Kind: c.Kind, Path: c.Path, Folder: c.Folder, Key: c.Key, Revision: c.Version}
}

// Destination is a named place for copies.
type Destination struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Address  string `json:"address"`
	Keep     int    `json:"keep"`
	ReadDays int    `json:"read_days"`
	// Credentials always starts with the program's own.
	Credentials []Credential `json:"credentials"`
}

// SecretName is the secret the blocks ask for, for one credential of this kind.
func SecretName(kind, variable string) string {
	switch {
	case variable != "":
		return "backup-" + strings.ReplaceAll(strings.ToLower(variable), "_", "-")
	case kind == Rclone:
		return "backup-rclone"
	}
	return "backup-password"
}

// SecretVariables is the value of the BACKUP_SECRETS variable.
func (d Destination) SecretVariables() string {
	var names []string
	for _, c := range d.Credentials {
		if c.Variable != "" {
			names = append(names, c.Variable)
		}
	}
	return strings.Join(names, " ")
}

// Values are the stack variables that choosing d sets.
func (d Destination) Values() map[string]string {
	return map[string]string{VarName: d.Name, VarKind: d.Kind, VarAddress: d.Address,
		VarKeep: strconv.Itoa(d.Keep), VarReadDays: strconv.Itoa(d.ReadDays), VarSecrets: d.SecretVariables()}
}

var (
	validName     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
	validVariable = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	rcloneAddress = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+ -]*:[^@']*$`)
	sftpUser      = regexp.MustCompile(`^sftp:(//)?[^:/@]+@[^@]+$`)
)

// CheckAddress refuses an address that carries a password, as the blocks do.
// Its errors never repeat the address.
func CheckAddress(kind, address string) error {
	if address == "" || len(address) > 1024 || strings.IndexFunc(address, func(r rune) bool { return r < ' ' || r == 0x7f }) >= 0 {
		return errors.New("enter an address of one line")
	}
	switch kind {
	case Restic:
		if strings.Contains(address, "?") || (strings.Contains(address, "@") && !sftpUser.MatchString(address)) {
			return errors.New("the address must hold no password, token or query: give credentials as secrets")
		}
	case Rclone:
		if !rcloneAddress.MatchString(address) || strings.Contains(address, "://") {
			return errors.New("the address must be remote:path, with a remote of the settings file and no password")
		}
	default:
		return errors.New("choose restic or rclone")
	}
	return nil
}

// Check validates a destination as typed.
func (d Destination) Check() error {
	if !validName.MatchString(d.Name) {
		return errors.New("the name is letters, digits, “_”, “.” and “-”, up to 63")
	}
	if err := CheckAddress(d.Kind, d.Address); err != nil {
		return err
	}
	if d.Keep < 1 || d.Keep > 1000 || d.ReadDays < 1 || d.ReadDays > 3650 {
		return errors.New("keep 1 to 1000, and read back every 1 to 3650 days")
	}
	if len(d.Credentials) == 0 || d.Credentials[0].Variable != "" {
		return errors.New("the program’s own secret is missing")
	}
	if len(d.Credentials) > 1 && d.Kind != Restic {
		return errors.New("an rclone destination takes everything from its settings file")
	}
	seen := map[string]bool{}
	for i, c := range d.Credentials {
		if i > 0 && !validVariable.MatchString(c.Variable) {
			return errors.New("an environment variable is upper-case letters, digits and “_”")
		}
		name := SecretName(d.Kind, c.Variable)
		if !secretfiles.ValidName(name) || seen[name] {
			return errors.New("each environment variable is given once, and is not too long")
		}
		seen[name] = true
		if b := c.Binding(); b != nil && (b.Kind != secrets.KindVault && b.Kind != secrets.KindInfisical || !secrets.ValidSelector(b.Selector())) {
			return errors.New("a secret reference is not complete")
		}
	}
	return nil
}

// Store reads and writes the file in a data directory.
type Store struct {
	path string
	mu   sync.Mutex
	file []Destination // of the settings file, read in place of the saved
}

// Open returns the store of dataDir. Nothing is created until the first save.
func Open(dataDir string) *Store { return &Store{path: filepath.Join(dataDir, File)} }

// List is every destination, by name.
func (s *Store) List() ([]Destination, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	saved, err := s.read()
	if err != nil {
		return nil, err
	}
	return s.withFile(saved), nil
}

func (s *Store) read() ([]Destination, error) {
	list, err := ownerfile.Read[Destination](s.path)
	if err != nil {
		return nil, ErrUnreadable
	}
	return list, nil
}

// Get is the destination of the name, or nil.
func (s *Store) Get(name string) (*Destination, error) {
	list, err := s.List()
	for i := range list {
		if list[i].Name == name {
			return &list[i], nil
		}
	}
	return nil, err
}

// Save adds a destination, or replaces the one of the same name.
func (s *Store) Save(d Destination) error {
	if err := d.Check(); err != nil {
		return err
	}
	return s.change(d.Name, d)
}

// Delete removes the destination of the name. Stacks keep what they were given.
func (s *Store) Delete(name string) error { return s.change(name) }

func (s *Store) change(name string, next ...Destination) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fixed(name) {
		return settingsfile.ErrSet
	}
	list, err := s.read()
	if err != nil {
		return err
	}
	list = append(slices.DeleteFunc(list, func(d Destination) bool { return d.Name == name }), next...)
	slices.SortFunc(list, func(a, b Destination) int { return strings.Compare(a.Name, b.Name) })
	if len(list) > 100 {
		return errors.New("too many destinations")
	}
	if ownerfile.Write(s.path, list) != nil {
		return errors.New("the destinations could not be saved")
	}
	return nil
}
