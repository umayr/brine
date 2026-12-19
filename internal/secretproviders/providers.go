// Package secretproviders loads the operator's secret provider connections
// (Vault KV v2, Infisical, allowlisted files) that managed secret bindings
// refer to. Provider values never enter configuration or durable history.
package secretproviders

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"syscall"

	"github.com/umayr/brine/internal/secrets"
)

// ErrUnavailable is returned for any provider policy problem; the reason stays
// in the operator's configuration, not in the error.
var ErrUnavailable = errors.New("secret providers unavailable; inspect the operator policy")

const maxPolicy = 1 << 20

// Connection is what the settings page shows of one provider connection.
type Connection struct{ ID, Kind, Endpoint, Scope string }

// policy is the operator file. The retired broker's "registrations" and
// "targets" are accepted and ignored so an existing file keeps working.
type policy struct {
	Version       int             `json:"version"`
	Providers     secrets.Config  `json:"providers"`
	Registrations json.RawMessage `json:"registrations"`
	Targets       json.RawMessage `json:"targets"`
}

// Providers serves managed secret bindings from the operator's connections.
type Providers struct {
	registry *secrets.Registry
	config   secrets.Config
}

func load(path string) (policy, error) {
	var p policy
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return p, ErrUnavailable
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return p, ErrUnavailable
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return p, ErrUnavailable
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Geteuid() {
		return p, ErrUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxPolicy+1))
	if err != nil || len(raw) > maxPolicy {
		return p, ErrUnavailable
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&p) != nil || dec.More() || p.Version != 1 {
		return p, ErrUnavailable
	}
	return p, nil
}

// Open reads the policy file. An empty path means no providers: nil, nil.
func Open(policyFile string) (*Providers, error) {
	if policyFile == "" {
		return nil, nil
	}
	p, err := load(policyFile)
	if err != nil {
		return nil, ErrUnavailable
	}
	registry, err := secrets.New(p.Providers)
	if err != nil {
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
