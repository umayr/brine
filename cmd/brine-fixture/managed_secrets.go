package main

import (
	"context"

	"github.com/umayr/brine/internal/secretproviders"
	"github.com/umayr/brine/internal/secrets"
)

// fixtureProviders lists synthetic connections and acquires nothing.
type fixtureProviders struct{}

func (fixtureProviders) Acquire(context.Context, secrets.Selector) (secrets.Value, error) {
	return secrets.Value{}, secrets.ErrUnavailable
}

func (fixtureProviders) ManagedConnections() []secretproviders.Connection {
	return []secretproviders.Connection{{ID: "infisical", Kind: "Infisical"}, {ID: "vault", Kind: "Vault KV v2"}}
}

func (fixtureProviders) View() secretproviders.View { return fixtureProviders{} }
