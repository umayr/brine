package host

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/docker/distribution/registry/client/auth/challenge"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// ErrLoginRefused means the registry was sent the login and did not take it.
var ErrLoginRefused = errors.New("the registry refused it")

// Why a login was not sent. Each is said after "The login for a registry was
// not sent: ".
var (
	ErrLoginPlain       = errors.New("it has no HTTPS")
	ErrLoginTokens      = errors.New("its token service uses http")
	ErrLoginSentOn      = errors.New("it sends logins on to another address")
	ErrLoginPrivate     = errors.New("its token service is at a private address, which cannot be checked")
	ErrLoginCertificate = errors.New("this host does not trust its certificate")
	ErrLoginNoAnswer    = errors.New("it did not answer")
)

// LoginBlock is the one of these errors that says text, or nil. Text from
// another machine is only ever repeated through it.
func LoginBlock(text string) error {
	for _, err := range []error{ErrLoginPlain, ErrLoginTokens, ErrLoginSentOn, ErrLoginPrivate, ErrLoginCertificate, ErrLoginNoAnswer} {
		if err.Error() == text {
			return err
		}
	}
	return nil
}

// LoginGuard asks a registry over HTTP and lets a login go to that registry and
// to the token service it names itself, over HTTPS. Anything else the registry
// asks for blocks the login: engines would follow it.
type LoginGuard struct {
	registry string // host, with its port if it has one

	mu             sync.Mutex
	tokens         map[string]bool // hosts of the token services
	asked, refused bool
	silent         bool
	blocked        error
}

// NewLoginGuard guards the login of the registry at host, with its port if it
// has one.
func NewLoginGuard(host string) *LoginGuard {
	return &LoginGuard{registry: host, tokens: map[string]bool{}}
}

// Asked reports whether the registry wanted a login, and Refused whether it was
// sent one and did not take it.
func (g *LoginGuard) Asked() bool   { return g.read(func() bool { return g.asked }) }
func (g *LoginGuard) Refused() bool { return g.read(func() bool { return g.refused }) }

func (g *LoginGuard) read(f func() bool) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return f()
}

// Blocked is why the login must not be used, one of the errors above, or nil.
func (g *LoginGuard) Blocked() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.blocked == nil && g.silent {
		return ErrLoginNoAnswer
	}
	return g.blocked
}

// block keeps the first reason: what follows is often its consequence.
func (g *LoginGuard) block(why error) {
	if g.blocked == nil {
		g.blocked = why
	}
}

// RoundTrip is http.RoundTripper.
func (g *LoginGuard) RoundTrip(r *http.Request) (*http.Response, error) {
	sent := r.Header.Get("Authorization")
	g.mu.Lock()
	if sent != "" && (r.URL.Scheme != "https" || (r.URL.Host != g.registry && !g.tokens[r.URL.Host])) {
		g.block(ErrLoginSentOn)
		g.mu.Unlock()
		return nil, ErrLoginSentOn
	}
	g.mu.Unlock()
	answer, err := remote.DefaultTransport.RoundTrip(r)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.silent = err != nil
	if err != nil {
		if bad := (*tls.CertificateVerificationError)(nil); errors.As(err, &bad) {
			g.block(ErrLoginCertificate)
		}
		return nil, err
	}
	password := strings.HasPrefix(sent, "Basic ")
	// Docker posts the password to a token service, and a redirect can take what
	// is posted to any host.
	if to, err := answer.Location(); err == nil && password && (followed(r.URL, to) || (g.tokens[r.URL.Host] && to.Host != r.URL.Host)) {
		g.block(ErrLoginSentOn)
	}
	if r.URL.Host == g.registry && r.URL.Scheme != "https" {
		g.block(ErrLoginPlain)
	}
	if answer.StatusCode != http.StatusUnauthorized {
		return answer, nil
	}
	g.refused = g.refused || password
	if r.URL.Host != g.registry {
		return answer, nil
	}
	g.asked = true
	for _, c := range challenge.ResponseChallenges(answer) {
		if !strings.EqualFold(c.Scheme, "bearer") {
			continue
		}
		realm, err := url.Parse(c.Parameters["realm"])
		switch {
		case err != nil || realm.Scheme != "https":
			g.block(ErrLoginTokens)
		case private(realm.Hostname()):
			g.block(ErrLoginPrivate) // the registry library does not ask one
		default:
			g.tokens[realm.Host] = true
		}
	}
	return answer, nil
}

// followed reports whether a client that is redirected takes the login of the
// first address along to another: Go's, which the engines use, does so for the
// same host on any port and scheme, and for hosts below it.
func followed(from, to *url.URL) bool {
	a, b := strings.ToLower(from.Hostname()), strings.ToLower(to.Hostname())
	return (a == b || strings.HasSuffix(b, "."+a)) && (to.Scheme != "https" || to.Host != from.Host)
}

func private(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast())
}

const loginCheckTimeout = 30 * time.Second

// CheckLogin asks the login's registry for the image, as a pull does but
// through a [LoginGuard]. Nil means an engine may be given the login: the
// registry took it, or answered something else that the pull then says better.
// Otherwise it is ErrLoginRefused or why the login was not sent.
//
// The engine asks again by itself, so a registry that answers it differently is
// not caught.
func CheckLogin(ctx context.Context, image string, l Login) error {
	_, full := LoginReference(Docker, image)
	ref, err := name.ParseReference(full)
	if err != nil {
		return ErrLoginNoAnswer
	}
	ctx, cancel := context.WithTimeout(ctx, loginCheckTimeout)
	defer cancel()
	g := NewLoginGuard(ref.Context().RegistryStr())
	// What it answered is for the guard to say.
	_, _ = remote.Head(ref, remote.WithContext(ctx), remote.WithTransport(g), remote.WithAuth(&authn.Basic{Username: l.Username, Password: l.Password}),
		remote.WithRetryBackoff(remote.Backoff{Steps: 1}), remote.WithRetryStatusCodes())
	if err := g.Blocked(); err != nil {
		return err
	}
	if g.Refused() {
		return ErrLoginRefused
	}
	return nil
}
