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
}

// policy is the operator file.
type policy struct {
	Version   int            `json:"version"`
	Providers secrets.Config `json:"providers"`
}

// Providers serves managed secret bindings from the operator's connections.
type Providers struct {
	registry *secrets.Registry
	config   secrets.Config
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

// Open reads the policy file. An empty path means no providers: nil, nil.
func Open(policyFile string) (*Providers, error) {
	if policyFile == "" {
		return nil, nil
	}
	p, err := load(policyFile)
	if err != nil {
		return nil, err
	}
	registry, err := secrets.New(p.Providers)
	var broken *secrets.ConfigError
	switch {
	case errors.As(err, &broken):
		return nil, fmt.Errorf("%w: in the policy file, providers.%s", ErrUnavailable, broken.Rule)
	case err != nil:
		return nil, ErrUnavailable
	}
	return &Providers{registry, p.Providers}, nil
}

// Acquire reads one reference through the configured providers.
func (p *Providers) Acquire(ctx context.Context, s secrets.Selector) (secrets.Value, error) {
	return p.registry.Acquire(ctx, s)
}

// ManagedConnections lists the connections a managed binding may use. Local
// file sources are excluded because Dill reads files directly.
func (p *Providers) ManagedConnections() []Connection {
	return slices.DeleteFunc(connectionRows(p.config), func(c Connection) bool { return p.config.Connections[c.ID].Files != nil })
}

// Connections lists every configured connection.
func (p *Providers) Connections() []Connection { return connectionRows(p.config) }

func connectionRows(providers secrets.Config) []Connection {
	out := []Connection{}
	for id, c := range providers.Connections {
		row := Connection{ID: id}
		switch {
		case c.Vault != nil:
			row.Kind = "Vault KV v2"
			row.Endpoint = c.Vault.Endpoint
			row.Scope = c.Vault.Mount + "/" + c.Vault.PathPrefix
		case c.Infisical != nil:
			row.Kind = "Infisical"
			row.Endpoint = c.Infisical.Endpoint
			row.Folder = c.Infisical.Folder
			row.Scope = c.Infisical.ProjectID + " / " + c.Infisical.Environment + " / " + c.Infisical.Folder
		case c.Files != nil:
			row.Kind = "Local files"
			row.Scope = "Allowlisted sources"
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// SecretKind is the kind of the secrets that a managed connection gives.
func (c Connection) SecretKind() secrets.Kind {
	if c.Kind == "Vault KV v2" {
		return secrets.KindVault
	}
	return secrets.KindInfisical
}
