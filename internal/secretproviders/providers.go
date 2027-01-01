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
	"sync"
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
	// restore, or does not belong to the connection as it is now: it must be
	// given again before it works.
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
// owner's saved connections together. The saved ones change at once, atomically:
// one mutation lock covers read, compare, write and the snapshot swap, so two
// changes cannot publish an older view last, and a change in the middle of a
// batch never mixes two sets.
type Providers struct {
	fileCfg  secrets.Config // the operator's file; zero when there is none
	fileErr  error          // why the file could not be read, when it is there
	fileSet  bool           // the file is present and was read
	store    *savedStore    // the owner's saved connections; nil without a data dir
	savedErr error          // why the saved connections cannot be read, when they are there
	mu       sync.Mutex     // held over a whole change: read, compare, write, swap
	snapshot atomic.Pointer[snapshot]
}

// snapshot is one immutable view of the merged connections.
type snapshot struct {
	registry *secrets.Registry
	rows     []Connection
}

// View is one fixed set of connections for a batch of acquisitions. A batch
// acquires everything through one view, so a change in the middle never mixes
// two sets, and a token is never sent to an address other than the one it was
// signed in with.
type View interface {
	Acquire(context.Context, secrets.Selector) (secrets.Value, error)
}

// Acquire reads one reference through this fixed view.
func (s *snapshot) Acquire(ctx context.Context, sel secrets.Selector) (secrets.Value, error) {
	if s == nil || s.registry == nil {
		return secrets.Value{}, secrets.ErrInvalidSelector
	}
	return s.registry.Acquire(ctx, sel)
}

// View returns a fixed view of the connections as they are now.
func (p *Providers) View() View { return p.snapshot.Load() }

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
// without --secret-providers. A saved file that is there but cannot be read does
// not stop the start: the file's connections keep working and the page says the
// saved ones are unreadable. The policy file goes on stopping the start.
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

// reload rebuilds the merged snapshot and swaps it in. A saved file that cannot
// be read is kept out, not taken for none; the file's connections keep working.
func (p *Providers) reload() error {
	conns, savedCreds, err := p.saved()
	if err != nil {
		return err
	}
	snap, err := p.build(conns, savedCreds, nil, nil, "")
	if err != nil {
		var broken *secrets.ConfigError
		if errors.As(err, &broken) {
			return fmt.Errorf("%w: in the policy file, providers.%s", ErrUnavailable, broken.Rule)
		}
		return err
	}
	p.snapshot.Store(snap)
	return nil
}

// saved reads the saved connections, or nothing where the file is unreadable,
// and records why.
func (p *Providers) saved() ([]Saved, map[string]savedCredential, error) {
	if p.store == nil {
		p.savedErr = nil
		return nil, nil, nil
	}
	conns, creds, err := p.store.list()
	if err != nil {
		p.savedErr = err
		return nil, nil, nil
	}
	p.savedErr = nil
	return conns, creds, nil
}

// build makes the merged registry and rows from the file and the saved
// connections, with one change applied: replace adds or replaces a saved
// connection, removeID removes one. It is what a save validates before writing,
// and what reload swaps in. A saved connection whose name the file has is
// skipped, and a credential is used only where its identity matches.
func (p *Providers) build(conns []Saved, savedCreds map[string]savedCredential, replace *Saved, replaceCred *secrets.Credential, removeID string) (*snapshot, error) {
	cfg := secrets.Config{Version: secrets.SchemaVersion, Connections: map[string]secrets.ConnectionConfig{}}
	if p.fileSet {
		cfg.Version = p.fileCfg.Version
	}
	creds := secrets.Credentials{}
	rows := make([]Connection, 0, len(p.fileCfg.Connections)+len(conns)+1)
	for id, c := range p.fileCfg.Connections {
		cfg.Connections[id] = c
		rows = append(rows, Connection{ID: id, FromFile: true, Kind: kindOf(c), Endpoint: endpointOf(c), Scope: scopeOf(c), Folder: folderOf(c)})
	}
	replaced := false
	for _, sc := range conns {
		if sc.ID == removeID {
			continue
		}
		if replace != nil && sc.ID == replace.ID {
			sc = *replace
		}
		if _, fromFile := p.fileCfg.Connections[sc.ID]; fromFile {
			continue // the file's wins; a saved one cannot take its name
		}
		effective, has := savedCreds[sc.ID]
		if replace != nil && sc.ID == replace.ID {
			replaced = true
			if replaceCred != nil {
				effective = savedCredential{ID: sc.ID, Token: replaceCred.Token, ClientID: replaceCred.ClientID, ClientSecret: replaceCred.ClientSecret}
				has = true
			} else {
				has = false
			}
		}
		use := has && effective.matches(sc)
		rows = append(rows, Connection{ID: sc.ID, Kind: sc.displayKind(), Endpoint: sc.Endpoint, Scope: sc.scope(), Folder: sc.Folder, NeedsCredential: !use})
		if use {
			cfg.Connections[sc.ID] = sc.config()
			creds[sc.ID] = effective.secret()
		}
	}
	// A brand-new saved connection being added.
	if replace != nil && removeID == "" && !replaced {
		if _, fromFile := p.fileCfg.Connections[replace.ID]; !fromFile {
			use := replaceCred != nil
			rows = append(rows, Connection{ID: replace.ID, Kind: replace.displayKind(), Endpoint: replace.Endpoint, Scope: replace.scope(), Folder: replace.Folder, NeedsCredential: !use})
			if use {
				cfg.Connections[replace.ID] = replace.config()
				creds[replace.ID] = *replaceCred
			}
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	registry, err := secrets.NewWithCredentials(cfg, creds)
	if err != nil {
		return nil, err
	}
	return &snapshot{registry: registry, rows: rows}, nil
}

// Acquire reads one reference through the configured providers.
func (p *Providers) Acquire(ctx context.Context, s secrets.Selector) (secrets.Value, error) {
	return p.snapshot.Load().registry.Acquire(ctx, s)
}

// ManagedConnections lists the connections a managed binding may use. Local file
// sources are excluded because Dill reads files directly, and a connection that
// needs its credential again is not offered as if it worked.
func (p *Providers) ManagedConnections() []Connection {
	return slices.DeleteFunc(slices.Clone(p.snapshot.Load().rows), func(c Connection) bool {
		return c.Kind == "Local files" || c.NeedsCredential
	})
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

// SavedBroken is why the saved connections are there but cannot be read, or nil.
func (p *Providers) SavedBroken() error { return p.savedErr }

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
// saved connections are still as expect. add says this is a new connection: a
// name that is already taken is refused. An edit cannot change the kind, and an
// edit that changes the address or authority must give the credential again; an
// edit that does not may leave the field empty and keep the saved credential.
func (p *Providers) Save(c Saved, typed secrets.Credential, expect string, add bool) error {
	if p.store == nil {
		return ErrNoStore
	}
	if _, fromFile := p.fileCfg.Connections[c.ID]; fromFile {
		return ErrFromFile
	}
	if expect != p.Revision() {
		return ErrChanged
	}

	// Try the connection first, with the credential as it stands, without
	// holding the mutation lock.
	probe, err := p.peekCredential(c, typed, add)
	if err != nil {
		return err
	}
	if err := p.Check(c, probe); err != nil {
		return err
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	conns, savedCreds, err := p.store.list()
	if err != nil {
		return err
	}
	if p.store.revision(conns) != expect {
		return ErrChanged
	}
	cred, err := resolveCredential(conns, savedCreds, c, typed, add)
	if err != nil {
		return err
	}
	// Build the would-be state before writing anything.
	if _, err := p.build(conns, savedCreds, &c, cred, ""); err != nil {
		return err
	}
	if err := p.store.put(c, toSavedCredential(c, cred)); err != nil {
		return err
	}
	return p.reload()
}

// peekCredential resolves the credential to try with, reading the saved one
// where the field is left empty and nothing sensitive changed.
func (p *Providers) peekCredential(c Saved, typed secrets.Credential, add bool) (secrets.Credential, error) {
	conns, savedCreds, err := p.store.list()
	if err != nil {
		return secrets.Credential{}, err
	}
	cred, err := resolveCredential(conns, savedCreds, c, typed, add)
	if err != nil {
		return secrets.Credential{}, err
	}
	if cred == nil {
		return secrets.Credential{}, nil
	}
	return *cred, nil
}

// resolveCredential resolves the credential a save writes: the typed one, or,
// for an edit that leaves it empty and changes nothing sensitive, the saved one.
// It refuses an add whose name is taken and an edit that changes the kind.
func resolveCredential(conns []Saved, savedCreds map[string]savedCredential, c Saved, typed secrets.Credential, add bool) (*secrets.Credential, error) {
	var existing *Saved
	for i := range conns {
		if conns[i].ID == c.ID {
			existing = &conns[i]
			break
		}
	}
	empty := typed.Token == "" && typed.ClientID == "" && typed.ClientSecret == ""
	if add {
		if existing != nil {
			return nil, ErrTaken
		}
		return &typed, nil
	}
	if existing == nil {
		return nil, ErrNotFound
	}
	if existing.Kind != c.Kind {
		return nil, ErrKindChange
	}
	sensitive := existing.Endpoint != c.Endpoint || existing.CAPem != c.CAPem
	switch {
	case sensitive && empty:
		return nil, ErrCredentialAgain
	case !sensitive && empty:
		if cred, ok := savedCreds[c.ID]; ok && cred.matches(*existing) {
			kept := cred.secret()
			return &kept, nil
		}
		return nil, nil // no credential; the probe refuses it
	}
	return &typed, nil
}

func toSavedCredential(c Saved, cred *secrets.Credential) savedCredential {
	if cred == nil {
		return savedCredential{ID: c.ID}
	}
	return savedCredential{ID: c.ID, Token: cred.Token, ClientID: cred.ClientID, ClientSecret: cred.ClientSecret}
}

// Remove deletes a saved connection, refusing one from the file, only where the
// connections are still as expect. It builds the would-be state first, so a
// removal that cannot become a registry changes nothing. stillUnused, when set,
// runs under the same lock as the delete and refuses where something still uses
// the connection: a bind between the caller's check and the delete is then
// caught, not left on a missing connection.
func (p *Providers) Remove(id, expect string, stillUnused func() error) error {
	if p.store == nil {
		return ErrNoStore
	}
	if _, fromFile := p.fileCfg.Connections[id]; fromFile {
		return ErrFromFile
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	conns, savedCreds, err := p.store.list()
	if err != nil {
		return err
	}
	if p.store.revision(conns) != expect {
		return ErrChanged
	}
	if !slices.ContainsFunc(conns, func(c Saved) bool { return c.ID == id }) {
		return ErrNotFound
	}
	if stillUnused != nil {
		if err := stillUnused(); err != nil {
			return err
		}
	}
	if _, err := p.build(conns, savedCreds, nil, nil, id); err != nil {
		return err
	}
	if err := p.store.delete(id); err != nil {
		return err
	}
	return p.reload()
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
