// Package secretproviders loads the operator's secret provider connections
// (Vault KV v2, Infisical, allowlisted files) that managed secret bindings
// refer to. Provider values never enter configuration or durable history.
package secretproviders

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"sync/atomic"
	"syscall"

	"github.com/umayr/brine/internal/secrets"
)

// ErrUnavailable is returned for any provider policy problem. The error names
// the field or rule that failed, never a value from the file.
var ErrUnavailable = errors.New("secret providers unavailable")

func refused(rule string) error { return fmt.Errorf("%w: the policy file %s", ErrUnavailable, rule) }

const maxPolicy = 1 << 20

// Connection is what the settings page shows of one provider connection.
type Connection struct {
	ID, Kind, Endpoint, Scope string
	// Folder is an Infisical connection's own folder.
	Folder string
	// FromFile is a connection from the operator's file, which no page may
	// change or remove.
	FromFile bool
	// NeedsCredential is a saved connection whose credential did not survive a
	// restore: it must be given again before it works.
	NeedsCredential bool
}

// policy is the operator file.
type policy struct {
	Version   int            `json:"version"`
	Providers secrets.Config `json:"providers"`
}

func load(path string) (policy, error) {
	var p policy
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return p, refused("needs a clean absolute path")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return p, refused("does not exist")
	case errors.Is(err, syscall.ELOOP):
		return p, refused("must not be a symlink")
	case err != nil:
		return p, refused("cannot be opened")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return p, refused("must be a regular file")
	}
	if info.Mode().Perm()&0077 != 0 {
		return p, refused("must have no group or other permissions (mode 0600 or 0400)")
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Geteuid() {
		return p, refused("must be owned by the user Brine runs as")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxPolicy+1))
	if err != nil {
		return p, refused("cannot be read")
	}
	if len(raw) > maxPolicy {
		return p, refused("is larger than 1 MiB")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, refused(decodeRule(err))
	}
	if dec.More() {
		return p, refused("has something after its JSON object")
	}
	if p.Version != 1 {
		return p, refused("needs version 1")
	}
	return p, nil
}

// A field's name is shown only when it could not be a pasted credential.
var plainField = regexp.MustCompile(`^json: unknown field "([A-Za-z]{1,32})"$`)

func decodeRule(err error) string {
	if field := plainField.FindStringSubmatch(err.Error()); field != nil {
		return "has an unknown field " + strconv.Quote(field[1])
	}
	var syntax *json.SyntaxError
	var kind *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax):
		return "is not valid JSON at byte " + strconv.FormatInt(syntax.Offset, 10)
	case errors.As(err, &kind):
		return "has a value of the wrong type at byte " + strconv.FormatInt(kind.Offset, 10)
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "is not a whole JSON object"
	}
	return "has a field that is not in the documented form"
}

// Providers serves managed secret bindings from the operator's file and the
// owner's saved connections together. The saved ones change at once, atomically.
type Providers struct {
	fileCfg  secrets.Config // the operator's file; zero when there is none
	fileErr  error          // why the file could not be read, when it is there
	fileSet  bool           // the file is present and was read
	store    *savedStore    // the owner's saved connections; nil without a data dir
	snapshot atomic.Pointer[snapshot]
}

// snapshot is one immutable view of the merged connections.
type snapshot struct {
	registry *secrets.Registry
	rows     []Connection
}

// Open reads the policy file alone, as before. An empty path means no
// providers: nil, nil.
func Open(policyFile string) (*Providers, error) {
	p, err := openPolicy(policyFile)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, nil
	}
	if err := p.reload(); err != nil {
		return nil, err
	}
	return p, nil
}

// OpenService reads the policy file and the owner's saved connections together.
// It is always non-nil, so connections can be saved even where Brine was started
// without --secret-providers.
func OpenService(policyFile, dataDir string) (*Providers, error) {
	p := &Providers{store: newSavedStore(dataDir)}
	if policyFile != "" {
		if err := p.loadFile(policyFile); err != nil {
			return nil, err
		}
	}
	if err := p.reload(); err != nil {
		return nil, err
	}
	return p, nil
}

// openPolicy is Open before it builds the registry: the loaded file alone.
func openPolicy(policyFile string) (*Providers, error) {
	p := &Providers{}
	if policyFile == "" {
		return nil, nil
	}
	if err := p.loadFile(policyFile); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *Providers) loadFile(policyFile string) error {
	pol, err := load(policyFile)
	if err != nil {
		p.fileErr = err
		return err
	}
	p.fileCfg = pol.Providers
	p.fileErr = nil
	p.fileSet = true
	return nil
}

// reload rebuilds the merged snapshot. It fails where the file or the saved
// connections cannot be read, and never overwrites either.
func (p *Providers) reload() error {
	cfg := secrets.Config{Version: secrets.SchemaVersion, Connections: map[string]secrets.ConnectionConfig{}}
	if p.fileSet {
		cfg.Version = p.fileCfg.Version
	}
	for id, c := range p.fileCfg.Connections {
		cfg.Connections[id] = c
	}
	creds := secrets.Credentials{}
	var saved []Saved
	var savedCreds map[string]savedCredential
	if p.store != nil {
		var err error
		if saved, savedCreds, err = p.store.list(); err != nil {
			return err
		}
	}
	// A saved connection without its credential (after a restore) is listed and
	// shown as needing it again, but it is not in the registry: it must be given
	// its credential before it works.
	for _, sc := range saved {
		c, ok := savedCreds[sc.ID]
		if !ok {
			continue
		}
		cfg.Connections[sc.ID] = sc.config()
		creds[sc.ID] = c.secret()
	}
	registry, err := secrets.NewWithCredentials(cfg, creds)
	if err != nil {
		var broken *secrets.ConfigError
		if errors.As(err, &broken) {
			return fmt.Errorf("%w: in the policy file, providers.%s", ErrUnavailable, broken.Rule)
		}
		return err
	}
	rows := connectionRows(p.fileCfg, saved, savedCreds)
	p.snapshot.Store(&snapshot{registry: registry, rows: rows})
	return nil
}

// Acquire reads one reference through the configured providers.
func (p *Providers) Acquire(ctx context.Context, s secrets.Selector) (secrets.Value, error) {
	return p.snapshot.Load().registry.Acquire(ctx, s)
}

// ManagedConnections lists the connections a managed binding may use. Local
// file sources are excluded because Dill reads files directly.
func (p *Providers) ManagedConnections() []Connection {
	return slices.DeleteFunc(slices.Clone(p.snapshot.Load().rows), func(c Connection) bool { return c.Kind == "Local files" })
}

// Connections lists every configured connection.
func (p *Providers) Connections() []Connection { return slices.Clone(p.snapshot.Load().rows) }

// List is Connections, for the settings page.
func (p *Providers) List() []Connection { return slices.Clone(p.snapshot.Load().rows) }

// Revision names the saved connections as they are, for a save to refuse one
// that began from anything else.
func (p *Providers) Revision() string {
	if p.store == nil {
		return ""
	}
	conns, _, err := p.store.list()
	if err != nil {
		return ""
	}
	return p.store.revision(conns)
}

// FileBroken is why the policy file is there but cannot be read, or nil.
func (p *Providers) FileBroken() error { return p.fileErr }

// Get returns one saved connection, without its credential, or false when it is
// not saved (it may be from the file, or not there).
func (p *Providers) Get(id string) (Saved, bool, error) {
	if p.store == nil {
		return Saved{}, false, nil
	}
	conns, _, err := p.store.list()
	if err != nil {
		return Saved{}, false, err
	}
	for _, c := range conns {
		if c.ID == id {
			return c, true, nil
		}
	}
	return Saved{}, false, nil
}

// Credential returns one saved credential, for an edit that keeps it.
func (p *Providers) Credential(id string) (secrets.Credential, bool, error) {
	if p.store == nil {
		return secrets.Credential{}, false, nil
	}
	c, ok, err := p.store.credential(id)
	return c.secret(), ok, err
}

// Check validates one connection and its credential and tries it, so a save
// that would fail can be refused first. Nothing is written.
func (p *Providers) Check(c Saved, cred secrets.Credential) error {
	cfg := secrets.Config{Version: secrets.SchemaVersion, Connections: map[string]secrets.ConnectionConfig{c.ID: c.config()}}
	registry, err := secrets.NewWithCredentials(cfg, secrets.Credentials{c.ID: cred})
	if err != nil {
		return err
	}
	return registry.Probe(context.Background(), c.ID)
}

// Save validates and tries c, then saves it and its credential, only where the
// saved connections are still as expect. A connection whose name the file takes
// is refused.
func (p *Providers) Save(c Saved, cred secrets.Credential, expect string) error {
	if p.store == nil {
		return ErrNoStore
	}
	if _, fromFile := p.fileCfg.Connections[c.ID]; fromFile {
		return ErrFromFile
	}
	if expect != p.Revision() {
		return ErrChanged
	}
	if err := p.Check(c, cred); err != nil {
		return err
	}
	if err := p.store.save(c, savedCredential{ID: c.ID, Token: cred.Token, ClientID: cred.ClientID, ClientSecret: cred.ClientSecret}, expect); err != nil {
		return err
	}
	return p.reload()
}

// Remove deletes a saved connection, refusing one from the file, only where the
// connections are still as expect.
func (p *Providers) Remove(id, expect string) error {
	if p.store == nil {
		return ErrNoStore
	}
	if _, fromFile := p.fileCfg.Connections[id]; fromFile {
		return ErrFromFile
	}
	if expect != p.Revision() {
		return ErrChanged
	}
	if err := p.store.remove(id, expect); err != nil {
		return err
	}
	return p.reload()
}

func connectionRows(fileCfg secrets.Config, saved []Saved, savedCreds map[string]savedCredential) []Connection {
	out := []Connection{}
	for id, c := range fileCfg.Connections {
		out = append(out, Connection{ID: id, FromFile: true, Kind: kindOf(c), Endpoint: endpointOf(c), Scope: scopeOf(c), Folder: folderOf(c)})
	}
	for _, sc := range saved {
		if _, fromFile := fileCfg.Connections[sc.ID]; fromFile {
			continue // the file's wins; a saved one cannot take its name
		}
		_, hasCred := savedCreds[sc.ID]
		out = append(out, Connection{ID: sc.ID, NeedsCredential: !hasCred, Kind: sc.displayKind(), Endpoint: sc.Endpoint, Scope: sc.scope(), Folder: sc.Folder})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func kindOf(c secrets.ConnectionConfig) string {
	switch {
	case c.Vault != nil:
		return "Vault KV v2"
	case c.Infisical != nil:
		return "Infisical"
	case c.Files != nil:
		return "Local files"
	}
	return ""
}

func endpointOf(c secrets.ConnectionConfig) string {
	switch {
	case c.Vault != nil:
		return c.Vault.Endpoint
	case c.Infisical != nil:
		return c.Infisical.Endpoint
	}
	return ""
}

func scopeOf(c secrets.ConnectionConfig) string {
	switch {
	case c.Vault != nil:
		return c.Vault.Mount + "/" + c.Vault.PathPrefix
	case c.Infisical != nil:
		return c.Infisical.ProjectID + " / " + c.Infisical.Environment + " / " + c.Infisical.Folder
	case c.Files != nil:
		return "Allowlisted sources"
	}
	return ""
}

func folderOf(c secrets.ConnectionConfig) string {
	if c.Infisical != nil {
		return c.Infisical.Folder
	}
	return ""
}

// SecretKind is the kind of the secrets that a managed connection gives.
func (c Connection) SecretKind() secrets.Kind {
	if c.Kind == "Vault KV v2" {
		return secrets.KindVault
	}
	return secrets.KindInfisical
}
