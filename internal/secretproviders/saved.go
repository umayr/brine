package secretproviders

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/secrets"
)

// The owner's saved connections live in two owner files: the non-secret part,
// which Brine backs up, and the credential, which it leaves out. After a
// restore the connection is there and shown as needing its credential again.
const (
	connectionsFile = "provider-connections.json"
	credentialsFile = "provider-credentials.json"
)

// Saved is one saved connection's non-secret part, as the form holds it and as
// it is kept on disk. Its credential is never here.
type Saved struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"` // "vault" or "infisical"
	Endpoint    string `json:"endpoint"`
	Mount       string `json:"mount,omitempty"`
	PathPrefix  string `json:"path_prefix,omitempty"`
	ProjectID   string `json:"project_id,omitempty"`
	Environment string `json:"environment,omitempty"`
	Folder      string `json:"folder,omitempty"`
	CAPem       string `json:"ca_pem,omitempty"`
}

// config is the connection as secrets.Config takes it, without its credential.
func (s Saved) config() secrets.ConnectionConfig {
	switch s.Kind {
	case "vault":
		return secrets.ConnectionConfig{Vault: &secrets.VaultConfig{
			Endpoint: s.Endpoint, Mount: s.Mount, PathPrefix: s.PathPrefix, CAPem: s.CAPem,
		}}
	case "infisical":
		return secrets.ConnectionConfig{Infisical: &secrets.InfisicalConfig{
			Endpoint: s.Endpoint, ProjectID: s.ProjectID, Environment: s.Environment, Folder: s.Folder, CAPem: s.CAPem,
		}}
	}
	return secrets.ConnectionConfig{}
}

// displayKind is the kind the settings page shows.
func (s Saved) displayKind() string {
	if s.Kind == "infisical" {
		return "Infisical"
	}
	return "Vault KV v2"
}

// scope is the connection's own scope, as the page shows it.
func (s Saved) scope() string {
	if s.Kind == "infisical" {
		return s.ProjectID + " / " + s.Environment + " / " + s.Folder
	}
	return s.Mount + "/" + s.PathPrefix
}

// savedCredential is one connection's credential, by ID.
type savedCredential struct {
	ID           string `json:"id"`
	Token        string `json:"token,omitempty"`
	ClientID     string `json:"client_id,omitempty"`
	ClientSecret string `json:"client_secret,omitempty"`
}

func (c savedCredential) secret() secrets.Credential {
	return secrets.Credential{Token: c.Token, ClientID: c.ClientID, ClientSecret: c.ClientSecret}
}

// ErrUnreadable means a saved-connections file is there and cannot be used. It
// is never read as "no connections".
var ErrUnreadable = errors.New("the saved provider connections cannot be read")

// ErrNotFound is a saved connection that does not exist.
var ErrNotFound = errors.New("there is no such connection")

// ErrChanged is a save that began from another page's connections: reload.
var ErrChanged = errors.New("the connections changed since this page was loaded; reload it")

// ErrFromFile is a connection that comes from the operator's file, which no
// page may change or remove.
var ErrFromFile = errors.New("that connection is set by the policy file")

// ErrNoStore is a save where Brine has no data directory to keep connections.
var ErrNoStore = errors.New("there is nowhere to save provider connections")

// savedStore reads and writes the two owner files.
type savedStore struct {
	conns string
	creds string
	mu    sync.Mutex
}

func newSavedStore(dataDir string) *savedStore {
	return &savedStore{
		conns: filepath.Join(dataDir, connectionsFile),
		creds: filepath.Join(dataDir, credentialsFile),
	}
}

// list returns the saved connections and their credentials, by ID. A file that
// is there but unreadable is an error, never none.
func (s *savedStore) list() (conns []Saved, creds map[string]savedCredential, err error) {
	conns, err = ownerfile.Read[Saved](s.conns)
	if err != nil {
		return nil, nil, ErrUnreadable
	}
	entries, err := ownerfile.Read[savedCredential](s.creds)
	if err != nil {
		return nil, nil, ErrUnreadable
	}
	creds = make(map[string]savedCredential, len(entries))
	for _, c := range entries {
		creds[c.ID] = c
	}
	return conns, creds, nil
}

// revision names the saved connections as they are, without credentials. A save
// refuses one that began from anything else.
func (s *savedStore) revision(conns []Saved) string {
	ordered := slices.Clone(conns)
	slices.SortFunc(ordered, func(a, b Saved) int { return strings.Compare(a.ID, b.ID) })
	h := sha256.New()
	for _, c := range ordered {
		raw, _ := json.Marshal(c)
		_, _ = h.Write(raw)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// save writes one connection and its credential, replacing one of the same ID,
// only where the connections are still as expect. A file that is there but
// unreadable is never overwritten.
func (s *savedStore) save(conn Saved, cred savedCredential, expect string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	conns, creds, err := s.list()
	if err != nil {
		return err
	}
	if s.revision(conns) != expect {
		return ErrChanged
	}
	kept := make([]Saved, 0, len(conns)+1)
	for _, c := range conns {
		if c.ID != conn.ID {
			kept = append(kept, c)
		}
	}
	if err := ownerfile.Write(s.conns, append(kept, conn)); err != nil {
		return ErrUnreadable
	}
	keptCreds := make([]savedCredential, 0, len(creds)+1)
	for _, c := range creds {
		if c.ID != conn.ID {
			keptCreds = append(keptCreds, c)
		}
	}
	if err := ownerfile.Write(s.creds, append(keptCreds, cred)); err != nil {
		return ErrUnreadable
	}
	return nil
}

// remove deletes one connection and its credential, only where the connections
// are still as expect.
func (s *savedStore) remove(id, expect string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	conns, creds, err := s.list()
	if err != nil {
		return err
	}
	if s.revision(conns) != expect {
		return ErrChanged
	}
	found := false
	kept := make([]Saved, 0, len(conns))
	for _, c := range conns {
		if c.ID == id {
			found = true
			continue
		}
		kept = append(kept, c)
	}
	if !found {
		return ErrNotFound
	}
	if err := ownerfile.Write(s.conns, kept); err != nil {
		return ErrUnreadable
	}
	keptCreds := make([]savedCredential, 0, len(creds))
	for _, c := range creds {
		if c.ID != id {
			keptCreds = append(keptCreds, c)
		}
	}
	if err := ownerfile.Write(s.creds, keptCreds); err != nil {
		return ErrUnreadable
	}
	return nil
}

// credential returns one saved credential, for the handler to reuse it when an
// edit leaves the field empty and nothing sensitive changed.
func (s *savedStore) credential(id string) (savedCredential, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, creds, err := s.list()
	if err != nil {
		return savedCredential{}, false, err
	}
	c, ok := creds[id]
	return c, ok, nil
}
