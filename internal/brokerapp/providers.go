package brokerapp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/umayr/brine/internal/secrets"
)

// Providers serves managed secret bindings from an operator policy that has no
// broker registrations, without any protected broker state.
type Providers struct {
	registry *secrets.Registry
	config   secrets.Config
}

// OpenProviders returns nil when the broker itself must be opened: whenever the
// policy registers a scope or target, or broker state exists or cannot be ruled
// out. Those cases keep Open's fail-closed rules.
func OpenProviders(data, policyFile string) (*Providers, error) {
	if policyFile == "" {
		return nil, nil
	}
	for _, path := range []string{filepath.Dir(statePath(data)), filepath.Join(data, "broker-protected")} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
	}
	p, _, err := loadPolicy(policyFile)
	if err != nil {
		return nil, ErrUnavailable
	}
	if len(p.Registrations) != 0 || len(p.Targets) != 0 {
		return nil, nil
	}
	registry, err := secrets.New(p.Providers)
	if err != nil {
		return nil, ErrUnavailable
	}
	return &Providers{registry, p.Providers}, nil
}

func (p *Providers) Acquire(ctx context.Context, s secrets.Selector) (secrets.Value, error) {
	return p.registry.Acquire(ctx, s)
}

// ManagedConnections lists the connections a managed binding may use. Local
// file sources are excluded because Dill reads files directly.
func (p *Providers) ManagedConnections() []Connection { return managedRows(p.config) }

func managedRows(config secrets.Config) []Connection {
	return slices.DeleteFunc(connectionRows(config), func(c Connection) bool { return config.Connections[c.ID].Files != nil })
}

// Acquire reads one reference through the broker's configured providers.
func (s *Service) Acquire(ctx context.Context, selector secrets.Selector) (secrets.Value, error) {
	if !s.Enabled() {
		return secrets.Value{}, secrets.ErrUnavailable
	}
	return s.registry.Acquire(ctx, selector)
}

// ManagedConnections lists the connections a managed binding may use.
func (s *Service) ManagedConnections() []Connection {
	if !s.Enabled() {
		return nil
	}
	return managedRows(s.policy.Providers)
}
