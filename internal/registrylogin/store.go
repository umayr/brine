// Package registrylogin keeps the owner's logins for image registries. They are
// written by the owner and read only for the requests that pull or check an
// image: nothing shows them again.
package registrylogin

import (
	"errors"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/ownerfile"
)

const (
	// File is the store's name in the data directory.
	File = "registry-logins.json"

	maxLogins = 100
)

// ErrUnreadable means the file is there and cannot be used. It is never read as
// "no logins".
var ErrUnreadable = errors.New("the saved registry logins cannot be read")

// Login is the login of one registry. Its password is only ever read by the
// caller of [Store.For].
type Login struct {
	Summary
	Username string `json:"username"`
	Password string `json:"password"`
}

// Summary is what may be shown of a login: nothing secret.
type Summary struct {
	// Registry is as host.LoginRegistry names it.
	Registry string `json:"registry"`
	// AllHosts lets every host use it, also those paired later. Otherwise only
	// Hosts may, by ID.
	AllHosts bool     `json:"all_hosts,omitempty"`
	Hosts    []string `json:"hosts,omitempty"`
}

// Allows reports whether the host may use the login.
func (s Summary) Allows(hostID string) bool { return s.AllHosts || slices.Contains(s.Hosts, hostID) }

// New checks a login as typed.
func New(registry, username, password string, allHosts bool, hosts []string) (Login, error) {
	registry = strings.ToLower(strings.TrimSpace(registry))
	// Podman's rule leaves out what does not name a registry, such as "acme",
	// a user of Docker Hub.
	name := host.LoginRegistry(host.Podman, registry+"/x")
	if name == "" || strings.Contains(registry, "/") || len(registry) > 259 {
		return Login{}, errors.New("enter the registry's address alone, such as ghcr.io or registry.example.com:5000")
	}
	if username == "" || password == "" || len(username) > 256 || len(password) > 4096 || strings.ContainsAny(username+password, "\x00\r\n") {
		return Login{}, errors.New("enter a user name and a password or token, each on one line")
	}
	if allHosts && ownOfHost(name) {
		return Login{}, errors.New("such an address is another registry on each host: choose the hosts that may use it")
	}
	if allHosts {
		hosts = nil
	} else if len(hosts) == 0 {
		return Login{}, errors.New("choose the hosts that may use it")
	}
	return Login{Summary{name, allHosts, hosts}, username, password}, nil
}

// ownOfHost reports whether each host would reach a registry of its own at the
// address, such as localhost:5000 or registry:5000. Whoever can listen there on
// one host is sent the login.
func ownOfHost(registry string) bool {
	name := registry
	if h, _, err := net.SplitHostPort(registry); err == nil {
		name = h
	}
	name = strings.Trim(name, "[].")
	if ip := net.ParseIP(name); ip != nil {
		return ip.IsLoopback() || ip.IsUnspecified()
	}
	// Digits alone are an address in a short form, such as 127.1.
	return !strings.Contains(name, ".") || strings.HasSuffix(name, ".localhost") || strings.Trim(name, "0123456789.") == ""
}

// Store reads and writes the file in a data directory.
type Store struct {
	path string
	mu   sync.Mutex
}

// Open returns the store of dataDir. Nothing is created until the first save.
func Open(dataDir string) *Store { return &Store{path: filepath.Join(dataDir, File)} }

func (s *Store) read() ([]Login, error) {
	logins, err := ownerfile.Read[Login](s.path)
	if err != nil {
		return nil, ErrUnreadable
	}
	return logins, nil
}

// change replaces the login of a registry with next, or removes it.
func (s *Store) change(registry string, next ...Login) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	logins, err := s.read()
	if err != nil {
		return err
	}
	logins = append(slices.DeleteFunc(logins, func(l Login) bool { return l.Registry == registry }), next...)
	if len(logins) > maxLogins {
		return errors.New("too many saved logins")
	}
	if ownerfile.Write(s.path, logins) != nil {
		return errors.New("the login could not be saved")
	}
	return nil
}

// List is every saved login, without its secrets.
func (s *Store) List() ([]Summary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	logins, err := s.read()
	if err != nil {
		return nil, err
	}
	out := make([]Summary, len(logins))
	for i, l := range logins {
		out[i] = l.Summary
	}
	return out, nil
}

// Save adds a login, or replaces the one of the same registry.
func (s *Store) Save(l Login) error { return s.change(l.Registry, l) }

// Delete removes the login of a registry.
func (s *Store) Delete(registry string) error { return s.change(registry) }

// For is the login the host may use for a registry, as a request to that host
// carries it, or nil when there is none.
func (s *Store) For(hostID, registry string) (*agentapi.RegistryCredentials, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	logins, err := s.read()
	if err != nil {
		return nil, err
	}
	for _, l := range logins {
		if l.Registry == registry && l.Allows(hostID) {
			return &agentapi.RegistryCredentials{Registry: l.Registry, Username: l.Username, Password: l.Password, Saved: true}, nil
		}
	}
	return nil, nil
}
