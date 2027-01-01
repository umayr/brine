// Package secrets acquires individual static secrets from operator-configured
// connections. Callers must authorize the binding and its connection alias
// before acquisition. This package does not expose routes or persist values.
//
// Each acquisition has a ten-second budget, with limits of 1 MiB per HTTP
// response, 8 KiB per credential file and 64 KiB per value. Remote providers
// accept string values only. Local values are returned as exact bytes.
package secrets

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"
)

const (
	SchemaVersion = 1
	MaxValueBytes = 64 << 10

	maxResponseBytes   = 1 << 20
	maxCredentialBytes = 8 << 10
	requestTimeout     = 10 * time.Second
	maxEntries         = 256 // connections, or sources per file connection
)

// Error is a fixed, safe-to-report classification. Provider diagnostics,
// URLs, filesystem paths, credentials and values are never attached.
type Error uint8

const (
	ErrInvalidConfig Error = iota + 1
	ErrInvalidSelector
	ErrDenied
	ErrNotFound
	ErrVersionMismatch
	ErrTooLarge
	ErrUnavailable
	ErrInvalidResponse
	ErrCanceled
	ErrDeadline
	ErrValueSerialization
)

func (e Error) Error() string {
	switch e {
	case ErrInvalidConfig:
		return "invalid secret provider configuration"
	case ErrInvalidSelector:
		return "invalid secret selector"
	case ErrDenied:
		return "secret acquisition denied"
	case ErrNotFound:
		return "secret not found"
	case ErrVersionMismatch:
		return "secret version mismatch"
	case ErrTooLarge:
		return "secret acquisition size limit exceeded"
	case ErrUnavailable:
		return "secret provider unavailable"
	case ErrInvalidResponse:
		return "invalid secret provider response"
	case ErrCanceled:
		return "secret acquisition canceled"
	case ErrDeadline:
		return "secret acquisition deadline exceeded"
	case ErrValueSerialization:
		return "secret value cannot be serialized"
	default:
		return "secret acquisition failed"
	}
}

// Value holds plaintext in memory only. Bytes explicitly returns a copy;
// callers are responsible for controlling the lifetime and use of that copy.
// This is not a memory erasure guarantee.
type Value struct {
	// A closure also keeps the bytes out of recursive fmt reflection when a
	// Value is embedded in an unexported field in another type.
	reveal   func() []byte
	release  func()
	revision string
}

const redacted = "[REDACTED]"

// NewValue makes a value of a copy of data. Only tests call it: those of other
// packages have no other way to stand in for a provider.
func NewValue(data []byte) (Value, error) {
	if len(data) > MaxValueBytes {
		return Value{}, ErrTooLarge
	}
	return newValue(append([]byte(nil), data...)), nil
}

func newValue(data []byte) Value {
	var mu sync.Mutex
	return Value{reveal: func() []byte { mu.Lock(); defer mu.Unlock(); return append([]byte{}, data...) }, release: func() { mu.Lock(); defer mu.Unlock(); clear(data); data = nil }}
}

// Close releases this value and all copies of it. It is idempotent and safe
// against concurrent Bytes calls. Copies returned earlier remain caller-owned.
// Clearing is best-effort lifetime reduction, not a memory erasure guarantee.
func (v Value) Close() {
	if v.release != nil {
		v.release()
	}
}

// Revision is provider-reported metadata; empty means unavailable, never a value hash.
func (v Value) Revision() string { return v.revision }

func (v Value) Bytes() []byte {
	if v.reveal == nil {
		return nil
	}
	return v.reveal()
}

func (Value) String() string   { return redacted }
func (Value) GoString() string { return redacted }
func (Value) Format(s fmt.State, _ rune) {
	_, _ = s.Write([]byte(redacted))
}
func (Value) MarshalJSON() ([]byte, error) { return nil, ErrValueSerialization }

type Kind string

const (
	KindVault     Kind = "vault-kv-v2"
	KindInfisical Kind = "infisical-static"
	KindFile      Kind = "file"
)

type Capabilities struct {
	Kind       Kind
	VersionPin bool
}

// Config and its connection details are operator input, never binding input.
// Exactly one provider configuration must be set for each connection.
// On platforms without the secure file reader (currently non-Linux), file
// acquisition and file-backed authentication fail closed.
type Config struct {
	Version     uint
	Connections map[string]ConnectionConfig
}

type ConnectionConfig struct {
	Vault     *VaultConfig
	Infisical *InfisicalConfig
	Files     *FilesConfig
}

// FileRef is a canonical absolute Linux path. Its components must not be
// symlinks, and the file must have one link, mode 0400 or 0600, and be owned by
// root or the effective UID. Credential files contain a single printable
// ASCII atom with an optional final LF or CRLF.
type FileRef struct{ Path string }

type VaultConfig struct {
	Endpoint   string // HTTPS origin, without an API path
	Mount      string // KV v2 mount
	PathPrefix string // mandatory scope within the mount
	TokenFile  FileRef
	CAFile     *CAFile
	CAPem      string // certificates pasted as PEM, instead of CAFile
}

type InfisicalConfig struct {
	Endpoint         string // HTTPS origin, without an API path
	ProjectID        string
	Environment      string
	Folder           string // absolute Infisical folder, e.g. /approved
	ClientIDFile     FileRef
	ClientSecretFile FileRef
	CAFile           *CAFile
	CAPem            string // certificates pasted as PEM, instead of CAFile
}

// CAFile holds the PEM certificates of the operator's own authority. A
// connection that has one trusts those instead of the system's. It is read
// once, by New.
type CAFile struct{ Path string }

type FilesConfig struct{ Sources map[string]FileRef }

// Selector is a binding reference, not a connection configuration. Exactly
// one provider selector must be set, and it must match the connection kind.
// Revision 0 selects the current version; a positive revision must match the
// version reported by the provider. File references do not support pinning.
type Selector struct {
	Version    uint
	Connection string
	Vault      *VaultSelector
	Infisical  *InfisicalSelector
	File       *FileSelector
}

type VaultSelector struct {
	Path     string // relative to the configured prefix
	Key      string
	Revision uint64
}

type InfisicalSelector struct {
	Folder   string // optional absolute folder within the configured folder scope
	Key      string
	Revision uint64
}

type FileSelector struct{ Source string }

// provider is the SecretSource contract: one configured connection of one
// kind. It stays unexported, and transports are injectable only by package
// tests. Every built-in implementation must hold these invariants, which
// contract_test.go checks through Registry:
//
//   - capabilities reports the configured connection's kind.
//   - A canceled context yields ErrCanceled, an exceeded deadline ErrDeadline.
//   - A value larger than MaxValueBytes yields ErrTooLarge.
//   - Every error is an Error, so it carries no endpoint URL, file path,
//     credential or secret value, and no plaintext accompanies it.
//   - A Value cannot be marshaled to JSON.
//   - A selector of another kind yields ErrInvalidSelector.
//   - An unknown connection name yields ErrDenied.
//
// Where the secure file reader is unavailable, acquisition that needs a file
// fails closed with ErrUnavailable before any request is sent.
type provider interface {
	capabilities() Capabilities
	acquire(context.Context, Selector) (Value, error)
}

// Credentials are the in-memory credentials of connections, by name. They never
// enter Config, are never serialized, and a Registry holds them only for its
// life. A connection not named reads its credential from its file as usual.
type Credentials map[string]Credential

// Credential is the credential of one connection, as the form takes it. Only the
// fields its kind uses are set. It never prints or marshals its value.
type Credential struct {
	Token        string // Vault token
	ClientID     string // Infisical universal-auth client ID
	ClientSecret string // Infisical universal-auth client secret
}

func (Credential) String() string   { return redacted }
func (Credential) GoString() string { return redacted }
func (Credential) Format(s fmt.State, _ rune) {
	_, _ = s.Write([]byte(redacted))
}
func (Credential) MarshalJSON() ([]byte, error) { return nil, ErrValueSerialization }

// Registry snapshots configuration and is safe for concurrent acquisition.
// It caches no file contents or HTTP responses, and an authentication token only
// where the caller asked for OneSignIn.
type Registry struct{ providers map[string]provider }

// New builds a Registry whose credentials are read from the files the
// configuration names.
func New(cfg Config) (*Registry, error) { return newRegistry(cfg, nil, nil) }

// NewWithCredentials builds a Registry like New, except the connections named
// in creds take their credentials from memory, not from files.
func NewWithCredentials(cfg Config, creds Credentials) (*Registry, error) {
	return newRegistry(cfg, creds, nil)
}

// testTransport is only for package tests. Public construction always uses
// verified HTTPS and never allows transport injection.
func newRegistry(cfg Config, creds Credentials, testTransport http.RoundTripper) (*Registry, error) {
	if cfg.Version != SchemaVersion {
		return nil, &ConfigError{"version must be 1"}
	}
	if len(cfg.Connections) > maxEntries {
		return nil, &ConfigError{"connections takes at most 256 entries"}
	}
	client := newHTTPClient(testTransport, nil)
	r := &Registry{providers: make(map[string]provider, len(cfg.Connections))}
	// In order, so that one file is always refused for the same reason.
	for _, name := range slices.Sorted(maps.Keys(cfg.Connections)) {
		connection := cfg.Connections[name]
		if !validName(name) {
			return nil, &ConfigError{"a name under connections must be letters, digits, _, - or ., not starting with ."}
		}
		if !exactlyOne(connection.Vault != nil, connection.Infisical != nil, connection.Files != nil) {
			return nil, &ConfigError{"connections.<name> must have exactly one of vault, infisical and files"}
		}
		cred, hasCred := creds[name]
		switch {
		case connection.Vault != nil:
			c := *connection.Vault
			origin, ok := parseOrigin(c.Endpoint, testTransport != nil)
			rules := []rule{
				{ok, "endpoint", originRule},
				{validRelativePath(c.Mount), "mount", pathRule},
				{validRelativePath(c.PathPrefix), "pathPrefix", pathRule},
			}
			if c.TokenFile.Path != "" {
				rules = append(rules, rule{validFileRef(c.TokenFile), "tokenFile.path", fileRule})
			} else {
				rules = append(rules, rule{hasCred && validCredential(cred.Token), "token", credentialRule})
			}
			if err := firstBroken("connections.<name>.vault.", rules); err != nil {
				return nil, err
			}
			own, err := caClient(client, c.CAFile, c.CAPem, "connections.<name>.vault.")
			if err != nil {
				return nil, err
			}
			r.providers[name] = vaultProvider{cfg: c, origin: origin, client: own, token: cred.Token, hasToken: hasCred && cred.Token != ""}
		case connection.Infisical != nil:
			c := *connection.Infisical
			origin, ok := parseOrigin(c.Endpoint, testTransport != nil)
			rules := []rule{
				{ok, "endpoint", originRule},
				{validName(c.ProjectID), "projectId", nameRule},
				{validName(c.Environment), "environment", nameRule},
				{validFolder(c.Folder), "folder", "must be / or a folder like /app/web"},
			}
			hasDirect := hasCred && (cred.ClientID != "" || cred.ClientSecret != "")
			if c.ClientIDFile.Path != "" || c.ClientSecretFile.Path != "" {
				rules = append(rules, rule{validFileRef(c.ClientIDFile), "clientIdFile.path", fileRule}, rule{validFileRef(c.ClientSecretFile), "clientSecretFile.path", fileRule})
			} else {
				rules = append(rules,
					rule{hasCred && validCredential(cred.ClientID), "clientId", credentialRule},
					rule{hasCred && validCredential(cred.ClientSecret), "clientSecret", credentialRule},
				)
			}
			if err := firstBroken("connections.<name>.infisical.", rules); err != nil {
				return nil, err
			}
			own, err := caClient(client, c.CAFile, c.CAPem, "connections.<name>.infisical.")
			if err != nil {
				return nil, err
			}
			r.providers[name] = infisicalProvider{cfg: c, origin: origin, client: own, name: name, clientID: cred.ClientID, clientSecret: cred.ClientSecret, hasDirect: hasDirect}
		case connection.Files != nil:
			sources := connection.Files.Sources
			if len(sources) == 0 || len(sources) > maxEntries {
				return nil, &ConfigError{"connections.<name>.files.sources takes 1 to 256 entries"}
			}
			p := make(fileProvider, len(sources))
			for alias, ref := range sources {
				if !validName(alias) || !validFileRef(ref) {
					return nil, &ConfigError{"connections.<name>.files.sources takes a name and a path that " + fileRule}
				}
				p[alias] = ref
			}
			r.providers[name] = p
		}
	}
	return r, nil
}

// ConfigError is the ErrInvalidConfig of New. It names the field and the rule
// it breaks, never anything the configuration holds.
type ConfigError struct{ Rule string }

func (e *ConfigError) Error() string     { return ErrInvalidConfig.Error() + ": " + e.Rule }
func (e *ConfigError) Is(err error) bool { return err == ErrInvalidConfig }

const (
	originRule     = "must be an https:// address with a host and at most a port: no path, query or user"
	nameRule       = "must be letters, digits, _, - or ., not starting with ."
	pathRule       = "must be a relative path of names of letters, digits, _, - or ., none starting with ."
	fileRule       = "must be a clean absolute path"
	credentialRule = "must be one line of printable ASCII, at most 8 KiB"
)

type rule struct {
	ok          bool
	field, says string
}

func firstBroken(prefix string, rules []rule) error {
	for _, r := range rules {
		if !r.ok {
			return &ConfigError{prefix + r.field + " " + r.says}
		}
	}
	return nil
}

func (r *Registry) Capabilities(connection string) (Capabilities, error) {
	p, err := r.lookup(connection)
	if err != nil {
		return Capabilities{}, err
	}
	return p.capabilities(), nil
}

func (r *Registry) lookup(connection string) (provider, error) {
	if !validName(connection) {
		return nil, ErrInvalidSelector
	}
	if r != nil {
		if p := r.providers[connection]; p != nil {
			return p, nil
		}
	}
	return nil, ErrDenied
}

// Acquire performs one bounded acquisition. The deadline covers the complete
// request, including login if required. File I/O assumes trusted local Linux
// filesystems: context is checked around syscalls, not used to interrupt them.
func (r *Registry) Acquire(ctx context.Context, s Selector) (Value, error) {
	if ctx == nil || !validSelector(s) {
		return Value{}, ErrInvalidSelector
	}
	p, err := r.lookup(s.Connection)
	if err != nil {
		return Value{}, err
	}
	kind := p.capabilities().Kind
	if (s.File != nil && kind != KindFile) || (s.Vault != nil && kind != KindVault) ||
		(s.Infisical != nil && kind != KindInfisical) {
		return Value{}, ErrInvalidSelector
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	if err := contextError(ctx); err != nil {
		return Value{}, err
	}
	v, err := p.acquire(ctx, s)
	if canceled := contextError(ctx); canceled != nil {
		return Value{}, canceled
	}
	return v, err
}

// Probe verifies that one connection works: it signs in with its credential and
// reads nothing else where that is possible. Files have nothing to verify, and
// a file connection is refused. The deadline is the same as an acquisition's.
func (r *Registry) Probe(ctx context.Context, connection string) error {
	if ctx == nil {
		return ErrInvalidSelector
	}
	p, err := r.lookup(connection)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	if err := contextError(ctx); err != nil {
		return err
	}
	switch p := p.(type) {
	case vaultProvider:
		return p.probe(ctx)
	case infisicalProvider:
		return p.probe(ctx)
	default:
		return ErrUnavailable
	}
}

func contextError(ctx context.Context) error {
	switch ctx.Err() {
	case context.Canceled:
		return ErrCanceled
	case context.DeadlineExceeded:
		return ErrDeadline
	default:
		return nil
	}
}

type fileProvider map[string]FileRef

func (fileProvider) capabilities() Capabilities { return Capabilities{Kind: KindFile} }

func (p fileProvider) acquire(ctx context.Context, s Selector) (Value, error) {
	ref, ok := p[s.File.Source]
	if !ok {
		return Value{}, ErrDenied
	}
	data, err := readProtectedFile(ctx, ref, MaxValueBytes)
	if err != nil {
		return Value{}, err
	}
	return newValue(data), nil
}

// Unsupported platforms must never fall back to following filesystem links.
var readProtectedFile = func(context.Context, FileRef, int) ([]byte, error) {
	return nil, ErrUnavailable
}
