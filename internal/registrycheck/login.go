package registrycheck

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/umayr/brine/dill/host"
)

// Login signs in to one registry.
type Login struct{ Username, Password string }

func (l Login) basic() authn.Authenticator {
	return &authn.Basic{Username: l.Username, Password: l.Password}
}

// TryLogin signs in to the registry as docker login does. Nil means it took the
// login. Otherwise it is host.ErrLoginRefused, ErrNotAsked, ErrNoAnswer or why
// host.LoginGuard blocked the login.
func TryLogin(ctx context.Context, registry string, login Login) error {
	reg, err := name.NewRegistry(registry)
	if err != nil {
		return ErrNoAnswer
	}
	g := host.NewLoginGuard(reg.RegistryStr())
	signed, err := transport.NewWithContext(ctx, reg, login.basic(), g, nil)
	if err == nil && g.Blocked() == nil && !g.Asked() {
		return ErrNotAsked
	}
	if err == nil {
		var request *http.Request
		if request, err = http.NewRequestWithContext(ctx, http.MethodGet, "https://"+reg.RegistryStr()+"/v2/", nil); err != nil {
			return ErrNoAnswer
		}
		var answer *http.Response
		if answer, err = signed.RoundTrip(request); err == nil {
			defer answer.Body.Close()
			err = transport.CheckError(answer, http.StatusOK)
		}
	}
	if err = explain(g, err); err == ErrNoAccess { // of no repository in particular
		return host.ErrLoginRefused
	}
	return err
}

// explain is what an error means of a registry asked with a login.
func explain(g *host.LoginGuard, err error) error {
	if blocked := g.Blocked(); blocked == host.ErrLoginNoAnswer {
		return ErrNoAnswer
	} else if blocked != nil {
		return blocked
	}
	if err == nil {
		return nil
	}
	if g.Refused() {
		return host.ErrLoginRefused
	}
	if err = classify(err); errors.Is(err, ErrLogin) {
		return ErrNoAccess
	}
	return err
}
