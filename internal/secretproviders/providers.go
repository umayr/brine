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
// owner's saved connections together.
type Providers struct {
	file     secrets.Config // the operator's file; zero when there is none
	store    *savedStore    // the owner's saved connections; nil without a data dir
	mu       sync.Mutex     // held over a whole change: read, compare, write, swap
	snapshot atomic.Pointer[snapshot]
}

// snapshot is one immutable view of the merged connections.
type snapshot struct {
	registry *secrets.Registry
	rows     []Connection
	// savedErr is why the saved connections are not among them.
	savedErr error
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
	return s.registry.Acquire(ctx, sel)
}

// View returns a fixed view of the connections as they are now.
func (p *Providers) View() View { return p.snapshot.Load() }

// Open reads the policy file alone. An empty path means no providers: nil, nil.
func Open(policyFile string) (*Providers, error) {
	if policyFile == "" {
		return nil, nil
	}
	return open(policyFile, nil)
}

// OpenService reads the policy file and the owner's saved connections together.
// It is never nil, so that a connection can be saved also where Brine was
// started without --secret-providers. Only the policy file can stop the start:
// saved connections that cannot be used are left out, and the page says so.
func OpenService(policyFile, dataDir string) (*Providers, error) {
	return open(policyFile, newSavedStore(dataDir))
}

func open(policyFile string, store *savedStore) (*Providers, error) {
	p := &Providers{file: secrets.Config{Version: secrets.SchemaVersion}, store: store}
	if policyFile != "" {
		policy, err := load(policyFile)
		if err != nil {
			return nil, err
		}
		p.file = policy.Providers
	}
	alone, err := p.build(nil, nil)
	var broken *secrets.ConfigError
	switch {
	case errors.As(err, &broken):
		return nil, fmt.Errorf("%w: in the policy file, providers.%s", ErrUnavailable, broken.Rule)
	case err != nil:
		return nil, ErrUnavailable
	}
	p.snapshot.Store(alone)
	p.reload()
	return p, nil
}

// reload swaps in the connections as they are on disk. Where the saved ones
// cannot be used, the file's go on alone.
func (p *Providers) reload() {
	if p.store == nil {
		return
	}
	conns, creds, err := p.store.list()
	if err == nil {
		var merged *snapshot
		if merged, err = p.build(conns, creds); err == nil {
			p.snapshot.Store(merged)
			return
		}
	}
	if alone, aloneErr := p.build(nil, nil); aloneErr == nil {
		alone.savedErr = err
		p.snapshot.Store(alone)
	}
}

// build merges the file's connections with saved ones. The file's win a name
// both have. A saved one without a credential of its own address is listed as
// needing it, and serves nothing.
func (p *Providers) build(conns []Saved, saved map[string]savedCredential) (*snapshot, error) {
	cfg := secrets.Config{Version: p.file.Version, Connections: map[string]secrets.ConnectionConfig{}}
	creds := secrets.Credentials{}
	rows := make([]Connection, 0, len(p.file.Connections)+len(conns))
	for id, c := range p.file.Connections {
		cfg.Connections[id] = c
		rows = append(rows, Connection{ID: id, FromFile: true, Kind: kindOf(c), Endpoint: endpointOf(c), Scope: scopeOf(c), Folder: folderOf(c)})
	}
	for _, c := range conns {
		if p.FromFile(c.ID) {
			continue
		}
		cred, ok := saved[c.ID]
		ok = ok && cred.matches(c)
		if ok {
			cfg.Connections[c.ID] = c.config()
			creds[c.ID] = cred.secret()
		}
		rows = append(rows, Connection{ID: c.ID, Kind: c.displayKind(), Endpoint: c.Endpoint, Scope: c.scope(), Folder: c.Folder, NeedsCredential: !ok})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	registry, err := secrets.NewWithCredentials(cfg, creds)
	if err != nil {
		return nil, err
	}
	return &snapshot{registry: registry, rows: rows}, nil
}

// FromFile reports whether the operator's file has a connection of that name.
func (p *Providers) FromFile(id string) bool {
	_, ok := p.file.Connections[id]
	return ok
}

// ManagedConnections lists the connections a managed binding may use. Local file
// sources are excluded because Dill reads files directly, and a connection that
// needs its credential again is not offered as if it worked.
func (p *Providers) ManagedConnections() []Connection {
	return slices.DeleteFunc(slices.Clone(p.snapshot.Load().rows), func(c Connection) bool {
		return c.LocalFiles() || c.NeedsCredential
	})
}

// List is every connection, for the settings page.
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

// SavedBroken is why the saved connections are there but cannot be used, or nil.
func (p *Providers) SavedBroken() error { return p.snapshot.Load().savedErr }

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
	if p.FromFile(c.ID) {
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
	if c.Revision, err = randomRevision(); err != nil {
		return err
	}
	conns = append(slices.DeleteFunc(conns, func(other Saved) bool { return other.ID == c.ID }), c)
	savedCreds[c.ID] = savedCredential{ID: c.ID, For: c.identity(), Token: cred.Token, ClientID: cred.ClientID, ClientSecret: cred.ClientSecret}
	return p.change(conns, savedCreds)
}

// change writes the saved connections and swaps them in. It builds them first:
// a state Brine could not open again is never written.
func (p *Providers) change(conns []Saved, creds map[string]savedCredential) error {
	next, err := p.build(conns, creds)
	if err != nil {
		return err
	}
	if err := p.store.write(conns, creds); err != nil {
		p.reload() // one of the two files may have been written
		return err
	}
	p.snapshot.Store(next)
	return nil
}

// peekCredential resolves the credential to try with, reading the saved one
// where the field is left empty and nothing sensitive changed.
func (p *Providers) peekCredential(c Saved, typed secrets.Credential, add bool) (secrets.Credential, error) {
	conns, savedCreds, err := p.store.list()
	if err != nil {
		return secrets.Credential{}, err
	}
	return resolveCredential(conns, savedCreds, c, typed, add)
}

// resolveCredential resolves the credential a save writes: the typed one, or,
// for an edit that leaves it empty and changes nothing sensitive, the saved one.
// It refuses an add whose name is taken and an edit that changes the kind.
func resolveCredential(conns []Saved, savedCreds map[string]savedCredential, c Saved, typed secrets.Credential, add bool) (secrets.Credential, error) {
	at := slices.IndexFunc(conns, func(other Saved) bool { return other.ID == c.ID })
	switch {
	case add && at >= 0:
		return secrets.Credential{}, ErrTaken
	case add:
		return typed, nil
	case at < 0:
		return secrets.Credential{}, ErrNotFound
	case conns[at].Kind != c.Kind:
		return secrets.Credential{}, ErrKindChange
	case typed != secrets.Credential{}:
		return typed, nil
	case conns[at].identity() != c.identity():
		return secrets.Credential{}, ErrCredentialAgain
	}
	if kept, ok := savedCreds[c.ID]; ok && kept.matches(c) {
		return kept.secret(), nil
	}
	return secrets.Credential{}, nil // none is saved: trying it says to give one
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
	if p.FromFile(id) {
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
	delete(savedCreds, id)
	return p.change(slices.DeleteFunc(conns, func(c Saved) bool { return c.ID == id }), savedCreds)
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

// LocalFiles reports whether the connection is files that Dill reads itself, so
// that no binding can use it.
func (c Connection) LocalFiles() bool { return c.Kind == "Local files" }

// SecretKind is the kind of the secrets that a managed connection gives.
func (c Connection) SecretKind() secrets.Kind {
	if c.Kind == "Vault KV v2" {
		return secrets.KindVault
	}
	return secrets.KindInfisical
}
