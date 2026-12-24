package registrycheck

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/docker/distribution/registry/client/auth/challenge"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

// Login signs in to one registry.
type Login struct{ Username, Password string }

func (l Login) basic() authn.Authenticator {
	return &authn.Basic{Username: l.Username, Password: l.Password}
}

// TryLogin signs in to the registry as docker login does. Nil means it took the
// login; ErrRefused, ErrNotAsked, ErrUnsafe and ErrNoAnswer say what else.
func TryLogin(ctx context.Context, registry string, login Login) error {
	reg, err := name.NewRegistry(registry)
	if err != nil {
		return ErrNoAnswer
	}
	g := newGuard(reg.RegistryStr())
	signed, err := transport.NewWithContext(ctx, reg, login.basic(), g, nil)
	if err == nil && g.scheme == "" {
		return ErrNotAsked
	}
	if err == nil {
		var request *http.Request
		if request, err = http.NewRequestWithContext(ctx, http.MethodGet, g.scheme+"://"+reg.RegistryStr()+"/v2/", nil); err != nil {
			return ErrNoAnswer
		}
		var answer *http.Response
		if answer, err = signed.RoundTrip(request); err == nil {
			defer answer.Body.Close()
			err = transport.CheckError(answer, http.StatusOK)
		}
	}
	if err = g.explain(err); err == ErrNoAccess { // of no repository in particular
		return ErrRefused
	}
	return err
}

// guard lets a login go to its registry and to the token service which that
// registry names itself, over HTTPS. A registry that redirects could otherwise
// have another host name the token service.
type guard struct {
	registry string // host, with its port if it has one

	mu sync.Mutex
	// scheme is how the registry asked for a login, empty until it did.
	scheme          string
	tokens          map[string]bool // scheme and host of the token services
	refused, unsafe bool
}

func newGuard(registry string) *guard { return &guard{registry: registry, tokens: map[string]bool{}} }

func (g *guard) RoundTrip(r *http.Request) (*http.Response, error) {
	sent := r.Header.Get("Authorization")
	if sent != "" && !g.may(r.URL) {
		return nil, ErrUnsafe
	}
	answer, err := remote.DefaultTransport.RoundTrip(r)
	if err != nil || answer.StatusCode != http.StatusUnauthorized {
		return answer, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refused = g.refused || strings.HasPrefix(sent, "Basic ")
	if r.URL.Host == g.registry {
		g.scheme = r.URL.Scheme
		for _, c := range challenge.ResponseChallenges(answer) {
			if realm, err := url.Parse(c.Parameters["realm"]); err == nil && strings.EqualFold(c.Scheme, "bearer") {
				g.tokens[realm.Scheme+"://"+realm.Host] = true
			}
		}
	}
	return answer, nil
}

func (g *guard) may(u *url.URL) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	ip := net.ParseIP(u.Hostname())
	loopback := u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())
	ok := (u.Scheme == "https" || loopback) && (u.Host == g.registry || g.tokens[u.Scheme+"://"+u.Host])
	g.unsafe = g.unsafe || !ok
	return ok
}

func (g *guard) explain(err error) error {
	if err == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	switch err = classify(err); {
	case g.unsafe:
		return ErrUnsafe
	case g.refused:
		return ErrRefused
	case errors.Is(err, ErrLogin):
		return ErrNoAccess
	}
	return err
}
