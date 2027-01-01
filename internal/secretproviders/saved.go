package secretproviders

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"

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
	// Revision is a random value renewed on every save, a credential-only one
	// included, so a page that began before any change is refused.
	Revision string `json:"revision,omitempty"`
}

// identity hashes what decides where and how the credential is sent: the kind,
// the address and the authority. A credential is used only where its identity
// matches its connection's.
func (s Saved) identity() string {
	h := sha256.New()
	_, _ = io.WriteString(h, s.Kind)
	_, _ = io.WriteString(h, "\x00")
	_, _ = io.WriteString(h, s.Endpoint)
	_, _ = io.WriteString(h, "\x00")
	_, _ = io.WriteString(h, s.CAPem)
	return hex.EncodeToString(h.Sum(nil))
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

// savedCredential is one connection's credential, by ID. Its For says which
// address and authority it belongs to.
type savedCredential struct {
	ID string `json:"id"`
	// For is the connection's identity this credential belongs to.
	For          string `json:"for"`
	Token        string `json:"token,omitempty"`
	ClientID     string `json:"client_id,omitempty"`
	ClientSecret string `json:"client_secret,omitempty"`
}

func (c savedCredential) secret() secrets.Credential {
	return secrets.Credential{Token: c.Token, ClientID: c.ClientID, ClientSecret: c.ClientSecret}
}

// matches reports whether this credential belongs to s.
func (c savedCredential) matches(s Saved) bool { return c.For != "" && c.For == s.identity() }

// String and GoString never show a credential.
func (savedCredential) String() string   { return "[REDACTED]" }
func (savedCredential) GoString() string { return "[REDACTED]" }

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

// ErrTaken is an add whose name is already a connection.
var ErrTaken = errors.New("a connection with that name is already there")

// ErrKindChange is an edit that would change a connection's kind.
var ErrKindChange = errors.New("a connection's kind cannot change")

// ErrCredentialAgain is an edit that changes where the credential is sent and
// left the credential empty.
var ErrCredentialAgain = errors.New("give the credential again")

// ErrNoStore is a save where Brine has no data directory to keep connections.
var ErrNoStore = errors.New("there is nowhere to save provider connections")

// InUse is a removal refused because something still uses the connection. It
// names the users.
type InUse struct{ Names []string }

func (e *InUse) Error() string { return "the connection is used by " + strings.Join(e.Names, ", ") }

// savedStore reads and writes the two owner files. Writes are serialized by the
// Providers mutation lock; reads are safe against them because each file is
// replaced in one step, and a credential is used only where its identity
// matches its connection's.
type savedStore struct {
	conns string
	creds string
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

// revision names the saved connections as they are: a hash of each connection's
// random revision. A save renews one connection's revision, so a page that began
// before any change — a rotated credential too — is refused.
func (s *savedStore) revision(conns []Saved) string {
	ordered := slices.Clone(conns)
	slices.SortFunc(ordered, func(a, b Saved) int { return strings.Compare(a.ID, b.ID) })
	h := sha256.New()
	for _, c := range ordered {
		_, _ = io.WriteString(h, c.ID)
		_, _ = io.WriteString(h, "\x00")
		_, _ = io.WriteString(h, c.Revision)
		_, _ = io.WriteString(h, "\x00")
	}
	return hex.EncodeToString(h.Sum(nil))
}

// randomRevision is a fresh random value, renewed on every save.
func randomRevision() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// write replaces both files. The caller serializes writes.
func (s *savedStore) write(conns []Saved, creds []savedCredential) error {
	if err := ownerfile.Write(s.conns, conns); err != nil {
		return ErrUnreadable
	}
	if err := ownerfile.Write(s.creds, creds); err != nil {
		return ErrUnreadable
	}
	return nil
}

// put replaces one connection and its credential, renewing the connection's
// revision and stamping the credential with its identity.
func (s *savedStore) put(conn Saved, cred savedCredential) error {
	conns, creds, err := s.list()
	if err != nil {
		return err
	}
	revision, err := randomRevision()
	if err != nil {
		return err
	}
	conn.Revision = revision
	cred.For = conn.identity()
	cred.ID = conn.ID
	kept := make([]Saved, 0, len(conns)+1)
	for _, c := range conns {
		if c.ID != conn.ID {
			kept = append(kept, c)
		}
	}
	keptCreds := make([]savedCredential, 0, len(creds)+1)
	for _, c := range creds {
		if c.ID != conn.ID {
			keptCreds = append(keptCreds, c)
		}
	}
	return s.write(append(kept, conn), append(keptCreds, cred))
}

// delete removes one connection and its credential.
func (s *savedStore) delete(id string) error {
	conns, creds, err := s.list()
	if err != nil {
		return err
	}
	kept := make([]Saved, 0, len(conns))
	for _, c := range conns {
		if c.ID != id {
			kept = append(kept, c)
		}
	}
	keptCreds := make([]savedCredential, 0, len(creds))
	for _, c := range creds {
		if c.ID != id {
			keptCreds = append(keptCreds, c)
		}
	}
	return s.write(kept, keptCreds)
}
